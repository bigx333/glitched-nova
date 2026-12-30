package protocol

import "time"

// PushSystemAndroid is a phone that Google's Firebase Cloud Messaging reaches.
const PushSystemAndroid = "android"

// PushFirebase is what the Android app needs to get an address for
// notifications. It is part of every such app, and no secret.
type PushFirebase struct {
	ProjectID string `json:"projectId"`
	AppID     string `json:"appId"`
	APIKey    string `json:"apiKey"`
	SenderID  string `json:"senderId"`
}

// PushStatus says whether the hub can send notifications, and to which phones.
type PushStatus struct {
	Firebase   *PushFirebase `json:"firebase,omitempty"`   // nil without keys
	KeyID      string        `json:"keyId,omitempty"`      // names the secret key, which never leaves the hub
	KeyProblem string        `json:"keyProblem,omitempty"` // why the hub can't use the keys that it has
	Phones     []PushPhone   `json:"phones"`
	// Told answers push.presence: the last notification that the phone got of
	// each thread, after the time that it named. ToldTo is the time to name next.
	Told   []PushTold `json:"told,omitempty"`
	ToldTo int64      `json:"toldTo,omitempty"`
}

// PushTold is what a phone shows of a thread: a request, which it removes once
// there is an answer, or the end of a run.
type PushTold struct {
	ThreadID  string `json:"threadId"`
	RequestID string `json:"requestId,omitempty"`
}

// PushPhone is a phone that the hub sends notifications to.
type PushPhone struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	System  string    `json:"system"`
	SeenAt  time.Time `json:"seenAt"`
	Problem string    `json:"problem,omitempty"` // why the last one didn't get there
	// SignInID names the remote token that the phone was paired with, which
	// push.signOut revokes. Without one it knows the hub's own token, and can
	// come back.
	SignInID string `json:"signInId,omitempty"`
}

// PushSignOutParams names a phone as the user saw it. The hub refuses if it has
// signed in another way since then.
type PushSignOutParams struct {
	PhoneID  string `json:"phoneId"`
	SignInID string `json:"signInId,omitempty"`
}

// PushSetKeysParams has the contents of the two files that Firebase gives out.
type PushSetKeysParams struct {
	GoogleServices string `json:"googleServices"` // google-services.json
	ServiceAccount string `json:"serviceAccount"` // the service account's key, a secret
}

// PushRegisterParams tells the hub where to send a phone's notifications. A
// phone says so each time it connects.
type PushRegisterParams struct {
	PhoneID string `json:"phoneId"` // made up by the phone
	Name    string `json:"name"`
	System  string `json:"system"`
	Token   string `json:"token"`
	HubRef  string `json:"hubRef"` // the phone's own ID for this hub, for the link in a notification
}

type PushPhoneParams struct {
	PhoneID string `json:"phoneId"`
}

// PushPresenceParams says whether the app is in front on a phone, which then
// shows by itself what happens. It holds for the connection that it comes on.
// The hub handles calls side by side, so a phone waits for the answer before it
// says something else.
type PushPresenceParams struct {
	PhoneID string `json:"phoneId"`
	InFront bool   `json:"inFront"`
	ToldTo  int64  `json:"toldTo,omitempty"` // the last PushStatus.ToldTo that the phone is through with
}
