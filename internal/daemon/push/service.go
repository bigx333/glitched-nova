package push

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/notice"
	"glitched-nova/internal/protocol"
)

const (
	forget       = 60 * 24 * time.Hour // phones without a visit, as one that lost its hub can't say so
	firstPause   = 10 * time.Second
	longestPause = 10 * time.Minute
)

// Hooks are what the service asks the hub.
type Hooks struct {
	// InFront reports whether the app is in front on a phone, and shows by
	// itself what happens.
	InFront func(ctx context.Context, phoneID string) bool
	// Text returns what a notification says. tell is false if the user isn't
	// told of the event, or is done with it. After an error it is asked again.
	Text func(ctx context.Context, ev store.PushEvent) (title, body string, tell bool, err error)
}

// Service sends events to the user's phones.
type Service struct {
	store *store.Store
	hooks Hooks
	keys  *keyFile
	fcm   *fcm
	now   func() time.Time
	kick  chan struct{}
}

func New(st *store.Store, dataDir string, hooks Hooks) *Service {
	return &Service{store: st, hooks: hooks, keys: newKeyFile(dataDir), fcm: newFCM(), now: time.Now, kick: make(chan struct{}, 1)}
}

// UseGoogle has the service send to another server, for tests.
func (s *Service) UseGoogle(base string) { s.fcm.tokenURL, s.fcm.sendURL = base+"/token", base }

func (s *Service) Status(ctx context.Context) (protocol.PushStatus, error) {
	out := protocol.PushStatus{Phones: []protocol.PushPhone{}}
	k, err := s.keys.get()
	if err != nil {
		return out, err
	}
	if k != nil {
		firebase := k.Firebase
		out.Firebase, out.KeyID = &firebase, k.KeyID
	}
	phones, err := s.store.PushPhones(ctx)
	for _, p := range phones {
		out.Phones = append(out.Phones, p.PushPhone)
	}
	return out, err
}

func (s *Service) SetKeys(p protocol.PushSetKeysParams) error {
	k, err := readKeys(p)
	if err != nil {
		return err
	}
	return s.keys.set(k)
}

func (s *Service) RemoveKeys() error { return s.keys.set(nil) }

// Register notes where a phone gets its notifications. tokenID is the remote
// token that it signed in with, if any.
func (s *Service) Register(ctx context.Context, p protocol.PushRegisterParams, tokenID string) error {
	switch {
	case p.PhoneID == "" || p.Token == "":
		return fail("The phone gave no address for notifications.")
	case p.System != protocol.PushSystemAndroid:
		return fail("This hub can only send notifications to Android phones.")
	}
	return s.store.RegisterPushPhone(ctx, store.PushPhone{
		PushPhone: protocol.PushPhone{ID: p.PhoneID, Name: cmp.Or(short(p.Name, 80), "Phone"), System: p.System},
		Token:     p.Token, HubRef: p.HubRef,
	}, tokenID)
}

// Active reports whether there is anyone to send to.
func (s *Service) Active(ctx context.Context) bool {
	k, _ := s.keys.get()
	if k == nil {
		return false
	}
	phones, err := s.store.PushPhones(ctx)
	return err == nil && len(phones) > 0
}

// Asked is called for a request on a machine that waits for the user, also if
// the hub finds it only later. A phone gets each once, and none from before it
// was registered.
func (s *Service) Asked(ctx context.Context, hostID string, r protocol.RuntimeRequest, since time.Time) {
	s.add(ctx, store.PushEvent{Key: "request:" + r.Key(), HostID: hostID, ThreadID: r.ThreadID, RequestID: r.ID}, since)
}

// Answered is called for a request that no longer waits.
func (s *Service) Answered(ctx context.Context, r protocol.RuntimeRequest) {
	if err := s.store.DropPush(ctx, r.ThreadID, r.ID); err != nil {
		slog.Error("notifications for phones", "err", err)
	}
}

// Ended is called for the end of a run on a machine.
func (s *Service) Ended(ctx context.Context, hostID, threadID string, end protocol.RunEndDelta) {
	if _, ok := notice.RunEnd(end.Status, false); ok {
		s.add(ctx, store.PushEvent{Key: "run:" + threadID + "/" + end.RunID, HostID: hostID, ThreadID: threadID, RunStatus: end.Status}, s.now())
	}
}

func (s *Service) add(ctx context.Context, ev store.PushEvent, since time.Time) {
	if !s.Active(ctx) {
		return
	}
	ev.At = s.now()
	if err := s.store.AddPush(ctx, ev, since); err != nil {
		slog.Error("notifications for phones", "err", err)
		return
	}
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Run sends what is due until ctx ends.
func (s *Service) Run(ctx context.Context) {
	for ctx.Err() == nil {
		next := s.sendDue(ctx)
		timer := time.NewTimer(min(max(next.Sub(s.now()), 0), time.Hour))
		select {
		case <-ctx.Done():
		case <-s.kick:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// sendDue sends all that is due, and returns when to look again.
func (s *Service) sendDue(ctx context.Context) time.Time {
	if err := s.store.SweepPushes(ctx, s.now().Add(-forget)); err != nil {
		slog.Error("notifications for phones", "err", err)
	}
	for {
		p, next, err := s.store.NextPush(ctx, s.now())
		if errors.Is(err, store.ErrNotFound) && next.IsZero() {
			return s.now().Add(time.Hour)
		} else if errors.Is(err, store.ErrNotFound) {
			return next
		}
		if err == nil {
			err = s.deliver(ctx, p)
		}
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("notifications for phones", "err", err)
			}
			return s.now().Add(time.Minute)
		}
	}
}

// deliver sends one notification, or settles what becomes of it. An error means
// that the hub couldn't even write that down.
func (s *Service) deliver(ctx context.Context, p store.Push) error {
	k, _ := s.keys.get()
	left := func() time.Duration { return p.At.Add(keepFor).Sub(s.now()) }
	if left() <= 0 || k == nil {
		return s.store.EndPush(ctx, p, false)
	}
	// First what takes time, as all of this may change meanwhile.
	access, err := s.fcm.login(ctx, k)
	var title, body string
	if err == nil {
		var tell bool
		if title, body, tell, err = s.hooks.Text(ctx, p.PushEvent); err == nil && !tell {
			return s.store.EndPush(ctx, p, false)
		}
	}
	if err == nil {
		if s.hooks.InFront(ctx, p.Phone.ID) || left() <= 0 {
			return s.store.EndPush(ctx, p, false)
		}
		now, _ := s.keys.get()
		if stands, err := s.store.PushStands(ctx, p); err != nil || !stands || now != k {
			return err // It is looked at again if it is still due.
		}
		err = s.fcm.send(ctx, k, access, message{to: p.Phone.Token, title: title, body: body, link: notice.ThreadLink(p.ThreadID, p.Phone.HubRef), ttl: left()})
	}
	if ctx.Err() != nil {
		return ctx.Err() // The hub stops, and tries again when it is back.
	}
	if now, _ := s.keys.get(); err != nil && now != k {
		return nil // Google refused the old key. It goes again with the new one.
	}
	if err == nil {
		return errors.Join(s.store.EndPush(ctx, p, true), s.store.SetPushProblem(ctx, p.Phone, ""))
	}
	refused, _ := errors.AsType[*sendError](err)
	if refused != nil && refused.gone {
		return s.store.RemovePushPhone(ctx, p.Phone.ID, p.Phone.Token)
	}
	pause := min(firstPause<<min(p.Attempts, 10), longestPause)
	if refused != nil {
		if err := s.store.SetPushProblem(ctx, p.Phone, refused.text); err != nil {
			return err
		}
		pause = max(pause, refused.after)
	}
	if refused != nil && refused.final {
		return s.store.EndPush(ctx, p, false)
	}
	return s.store.RetryPush(ctx, p, s.now().Add(pause))
}

// Phone returns a phone that is registered.
func (s *Service) Phone(ctx context.Context, id string) (store.PushPhone, error) {
	phones, err := s.store.PushPhones(ctx)
	for _, p := range phones {
		if p.ID == id {
			return p, nil
		}
	}
	return store.PushPhone{}, cmp.Or(err, fail("This phone isn't in the list any more."))
}

// Test sends a notification to a phone at once, also if the app is in front.
func (s *Service) Test(ctx context.Context, phoneID string) error {
	k, err := s.keys.get()
	if err != nil {
		return err
	}
	if k == nil {
		return fail("The hub has no key for notifications yet.")
	}
	p, err := s.Phone(ctx, phoneID)
	if err != nil {
		return err
	}
	access, err := s.fcm.login(ctx, k)
	if err == nil {
		err = s.fcm.send(ctx, k, access, message{to: p.Token, title: "Notifications from your hub work", ttl: time.Minute})
	}
	refused, _ := errors.AsType[*sendError](err)
	switch {
	case err == nil:
		return s.store.SetPushProblem(ctx, p, "")
	case refused == nil:
		return err
	case refused.gone:
		err = s.store.RemovePushPhone(ctx, p.ID, p.Token)
	default:
		err = s.store.SetPushProblem(ctx, p, refused.text)
	}
	return cmp.Or(err, fail("%s", refused.text))
}
