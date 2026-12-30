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
	forgetPhone  = 60 * 24 * time.Hour // without a visit, as one that lost its hub can't say so
	rememberDone = 24 * time.Hour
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

// Register notes where a phone gets its notifications. auth is what it
// connected with.
func (s *Service) Register(ctx context.Context, p protocol.PushRegisterParams, auth string) error {
	switch {
	case p.PhoneID == "" || p.Token == "":
		return fail("The phone gave no address for notifications.")
	case p.System != protocol.PushSystemAndroid:
		return fail("This hub can only send notifications to Android phones.")
	}
	return s.store.RegisterPushPhone(ctx, store.PushPhone{
		PushPhone: protocol.PushPhone{ID: p.PhoneID, Name: cmp.Or(short(p.Name, 80), "Phone"), System: p.System},
		Token:     p.Token, HubRef: p.HubRef,
	}, auth)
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

// Asked is called for a request that waits for the user.
func (s *Service) Asked(ctx context.Context, r protocol.RuntimeRequest, at time.Time) {
	s.add(ctx, store.PushEvent{Key: requestKey(r), ThreadID: r.ThreadID, RequestID: r.ID, At: at})
}

// Answered is called for a request that no longer waits.
func (s *Service) Answered(ctx context.Context, r protocol.RuntimeRequest) {
	if err := s.store.DropPush(ctx, requestKey(r)); err != nil {
		slog.Error("notifications for phones", "err", err)
	}
}

func requestKey(r protocol.RuntimeRequest) string { return "request:" + r.Key() }

// Ended is called for the end of a run.
func (s *Service) Ended(ctx context.Context, threadID string, end protocol.RunEndDelta, at time.Time) {
	if _, ok := notice.RunEnd(end.Status, false); ok {
		s.add(ctx, store.PushEvent{Key: "run:" + threadID + "/" + end.RunID, ThreadID: threadID, RunStatus: end.Status, At: at})
	}
}

func (s *Service) add(ctx context.Context, ev store.PushEvent) {
	if !s.Active(ctx) {
		return
	}
	if err := s.store.AddPush(ctx, ev); err != nil {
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
	now := s.now()
	if err := s.store.SweepPushes(ctx, now.Add(-forgetPhone), now.Add(-rememberDone)); err != nil {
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
	if s.now().Sub(p.At) >= keepFor || k == nil || s.hooks.InFront(ctx, p.Phone.ID) {
		return s.store.EndPush(ctx, p, false)
	}
	title, body, tell, err := s.hooks.Text(ctx, p.PushEvent)
	if err == nil {
		if !tell {
			return s.store.EndPush(ctx, p, false)
		}
		err = s.fcm.send(ctx, k, message{to: p.Phone.Token, title: title, body: body, link: notice.ThreadLink(p.ThreadID, p.Phone.HubRef)})
	}
	if ctx.Err() != nil {
		return ctx.Err() // The hub stops, and tries again when it is back.
	}
	if err == nil {
		return errors.Join(s.store.EndPush(ctx, p, true), s.store.SetPushProblem(ctx, p.Phone.ID, ""))
	}
	refused, _ := errors.AsType[*sendError](err)
	if refused != nil && refused.gone {
		return s.store.RemovePushPhone(ctx, p.Phone.ID, p.Phone.Token)
	}
	pause := min(firstPause<<min(p.Attempts, 10), longestPause)
	if refused != nil {
		if err := s.store.SetPushProblem(ctx, p.Phone.ID, refused.text); err != nil {
			return err
		}
		pause = max(pause, refused.after)
	}
	if refused != nil && refused.final {
		return s.store.EndPush(ctx, p, false)
	}
	return s.store.RetryPush(ctx, p.ID, s.now().Add(pause))
}
