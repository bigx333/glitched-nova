package protocol

import "time"

// PushSystemAndroid is a phone that Google's Firebase Cloud Messaging reaches.
const PushSystemAndroid = "android"

// PushSystemIOS is an iPhone, which Apple's Push Notification service reaches.
const PushSystemIOS = "ios"

// PushFirebase is what the Android app needs to get an address for
// notifications. It is part of every such app, and no secret.
type PushFirebase struct {
	ProjectID string `json:"projectId"`
	AppID     string `json:"appId"`
	APIKey    string `json:"apiKey"`
	SenderID  string `json:"senderId"`
}

// PushApple names the hub's Apple key. The key itself never leaves the hub.
type PushApple struct {
	KeyID  string `json:"keyId"`
	TeamID string `json:"teamId"`
}

// PushStatus says whether the hub can send notifications, and to which phones.
type PushStatus struct {
	Firebase   *PushFirebase `json:"firebase,omitempty"`   // nil without keys
	KeyID      string        `json:"keyId,omitempty"`      // names the secret key, which never leaves the hub
	Apple      *PushApple    `json:"apple,omitempty"`      // nil without a key for iPhones
	KeyProblem string        `json:"keyProblem,omitempty"` // why the hub can't use the keys that it has
	Phones     []PushPhone   `json:"phones"`
	// Asked answers push.register, and push.status for a phone: the threads whose questions may have been sent
	// to that phone.
	Asked []string `json:"asked,omitempty"`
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
	// Apple is the key for iPhones, which is saved instead if it is there.
	Apple *PushAppleKey `json:"apple,omitempty"`
}

// PushAppleKey is a key for the Apple Push Notification service.
type PushAppleKey struct {
	TeamID     string `json:"teamId"`
	KeyID      string `json:"keyId"`
	PrivateKey string `json:"privateKey"` // the .p8 file, a secret
}

// PushRemoveKeysParams names the system whose key goes. "" is Android.
type PushRemoveKeysParams struct {
	System string `json:"system,omitempty"`
}

// PushRegisterParams tells the hub where to send a phone's notifications. A
// phone says so each time it connects or its app comes to the front.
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
