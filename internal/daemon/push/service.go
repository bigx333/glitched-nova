package push

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"regexp"
	"slices"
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
	apns  *apns
	now   func() time.Time
	kick  chan struct{}
}

func New(st *store.Store, dataDir string, hooks Hooks) *Service {
	return &Service{store: st, hooks: hooks, keys: newKeyFile(dataDir), fcm: newFCM(), apns: newAPNs(), now: time.Now, kick: make(chan struct{}, 1)}
}

// UseGoogle has the service send to another server, for tests.
func (s *Service) UseGoogle(base string) { s.fcm.tokenURL, s.fcm.sendURL = base+"/token", base }

func (s *Service) Status(ctx context.Context) (protocol.PushStatus, error) {
	out := protocol.PushStatus{Phones: []protocol.PushPhone{}}
	k, err := s.keys.get()
	if err = cmp.Or(err, k.problem); err != nil {
		out.KeyProblem = err.Error()
	}
	if k.google != nil && k.google.rsa == nil {
		out.KeyProblem = unreadable.Error()
	} else if k.google != nil {
		firebase := k.google.Firebase
		out.Firebase, out.KeyID = &firebase, k.google.KeyID
	}
	if k.apple != nil {
		out.Apple = &protocol.PushApple{KeyID: k.apple.KeyID, TeamID: k.apple.TeamID}
		if k.apple.ec == nil {
			out.Apple.Problem = unreadable.Error()
		}
	}
	phones, err := s.store.PushPhones(ctx)
	for _, p := range phones {
		out.Phones = append(out.Phones, p.PushPhone)
	}
	return out, err
}

// SetKeys saves Google's key.
func (s *Service) SetKeys(p protocol.PushSetKeysParams) error {
	k, err := readKeys(p)
	if err != nil {
		return err
	}
	return s.keys.change(func(set *keySet) { set.google = k })
}

// RemoveKeys deletes Google's key.
func (s *Service) RemoveKeys() error {
	return s.keys.change(func(set *keySet) { set.google = nil })
}

func (s *Service) SetAppleKey(p protocol.PushAppleKey) error {
	k, err := readAppleKey(p)
	if err != nil {
		return err
	}
	return s.keys.change(func(set *keySet) { set.apple = k })
}

func (s *Service) RemoveAppleKey() error {
	return s.keys.change(func(set *keySet) { set.apple = nil })
}

var appleAddress = regexp.MustCompile(`^[0-9a-fA-F]{16,512}$`)

// Register notes where a phone gets its notifications. tokenID is the remote
// token that it signed in with, if any.
func (s *Service) Register(ctx context.Context, p protocol.PushRegisterParams, tokenID string) error {
	switch {
	case p.PhoneID == "" || p.Token == "":
		return fail("The phone gave no address for notifications.")
	case p.System == protocol.PushSystemIOS && !appleAddress.MatchString(p.Token):
		return fail("The phone gave an address that Apple doesn't use.")
	case p.System != protocol.PushSystemAndroid && p.System != protocol.PushSystemIOS:
		return fail("This hub can only send notifications to Android phones and iPhones.")
	}
	return s.store.RegisterPushPhone(ctx, store.PushPhone{
		PushPhone: protocol.PushPhone{ID: p.PhoneID, Name: cmp.Or(short(p.Name, 80), "Phone"), System: p.System},
		Token:     p.Token, HubRef: p.HubRef,
	}, tokenID)
}

// Active reports whether there is anyone to send to.
func (s *Service) Active(ctx context.Context) bool {
	k, _ := s.keys.get()
	if k == (keySet{}) {
		return false
	}
	phones, err := s.store.PushPhones(ctx)
	return err == nil && slices.ContainsFunc(phones, func(p store.PushPhone) bool { return k.of(p.System) != nil })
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
	if _, ok := notice.RunEnd(end.Status, end.StartedBy, false); ok {
		s.add(ctx, store.PushEvent{Key: "run:" + threadID + "/" + end.RunID, HostID: hostID, ThreadID: threadID, RunStatus: end.Status, StartedBy: end.StartedBy}, s.now())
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

// key returns the one for a phone, or nil.
func (s *Service) key(p store.PushPhone) any {
	k, _ := s.keys.get()
	return k.of(p.System)
}

// sender does what takes time before anything can be sent with a key.
func (s *Service) sender(ctx context.Context, key any) (send func(message) error, err error) {
	if k, ok := key.(*appleKey); ok {
		return func(m message) error { return s.apns.send(ctx, k, m) }, nil
	}
	k := key.(*keys)
	access, err := s.fcm.login(ctx, k)
	return func(m message) error { return s.fcm.send(ctx, k, access, m) }, err
}

// deliver sends one notification, or settles what becomes of it. An error means
// that the hub couldn't even write that down.
func (s *Service) deliver(ctx context.Context, p store.Push) error {
	k := s.key(p.Phone)
	left := func() time.Duration { return p.At.Add(keepFor).Sub(s.now()) }
	if left() <= 0 || k == nil {
		return s.store.EndPush(ctx, p, false)
	}
	// First what takes time, as all of this may change meanwhile.
	send, err := s.sender(ctx, k)
	var title, body string
	if err == nil {
		var tell bool
		if title, body, tell, err = s.hooks.Text(ctx, p.PushEvent); err == nil && !tell {
			return s.store.EndPush(ctx, p, false)
		}
	}
	if err == nil {
		if left() <= 0 {
			return s.store.EndPush(ctx, p, false)
		}
		if stands, err := s.store.PushStands(ctx, p); err != nil || !stands || s.key(p.Phone) != k {
			return err // It is looked at again if it is still due.
		}
		err = send(message{to: p.Phone.Token, title: title, body: body, link: notice.PushLink(p.ThreadID, p.Phone.HubRef, p.RequestID != ""), ttl: left(), seen: p.Phone.SeenAt})
	}
	if ctx.Err() != nil {
		return ctx.Err() // The hub stops, and tries again when it is back.
	}
	if err == nil {
		return errors.Join(s.store.EndPush(ctx, p, true), s.store.SetPushProblem(ctx, p.Phone, ""))
	}
	// What Google or Apple refused counts only for the key that it was sent with.
	// It goes again if there is another now.
	_, err = s.keys.while(p.Phone.System, k, func() error {
		refused, _ := errors.AsType[*sendError](err)
		if refused != nil && refused.gone {
			return s.store.RemoveGonePhone(ctx, p.Phone)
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
	})
	return err
}

// Test sends a notification to a phone at once, also if the app is in front.
func (s *Service) Test(ctx context.Context, phoneID string) error {
	p, err := s.store.PushPhone(ctx, phoneID)
	if errors.Is(err, store.ErrNotFound) {
		return fail("This phone isn't in the list any more.")
	}
	if err != nil {
		return err
	}
	k := s.key(p)
	if k == nil {
		return fail("The hub has no key that it can use for notifications to this phone.")
	}
	send, err := s.sender(ctx, k)
	if err == nil {
		err = send(message{to: p.Token, title: "Notifications from your hub work", ttl: time.Minute, seen: p.SeenAt})
	}
	if err == nil {
		return s.store.SetPushProblem(ctx, p, "")
	}
	is, wrong := s.keys.while(p.System, k, func() error {
		refused, _ := errors.AsType[*sendError](err)
		switch {
		case refused == nil:
			return err
		case refused.gone:
			err = s.store.RemoveGonePhone(ctx, p)
		default:
			err = s.store.SetPushProblem(ctx, p, refused.text)
		}
		return cmp.Or(err, fail("%s", refused.text))
	})
	if !is {
		return fail("The hub's key was changed meanwhile. Send the test again.")
	}
	return wrong
}
