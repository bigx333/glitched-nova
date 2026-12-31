package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const madeUpLogin = "made-up-login"

func knows(logins ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		AnswerLoginProof(w, r, "novad", func(context.Context) (hashes []string, err error) {
			for _, login := range logins {
				hashes = append(hashes, HashToken(login))
			}
			return hashes, nil
		})
	}
}

// Only novad's own 404 means that it is too old. Anything else may pass, or is wrong.
func TestAskLoginProof(t *testing.T) {
	var nonces [][]byte
	var earlier []byte
	says := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", says(http.StatusOK, "{}"))
	for _, tc := range []struct {
		name  string
		serve http.HandlerFunc
		want  error // or nil for a proof
		other bool  // an error that says nothing about the login
	}{
		{"it knows the login", knows("another", madeUpLogin), nil, false},
		{"it knows another one", knows("another"), ErrLoginUnknown, false},
		{"it repeats an earlier answer", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(earlier) }, ErrNotProven, false},
		{"it says another ID with an earlier answer", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(bytes.Replace(earlier, []byte("novad"), []byte("other"), 1))
		}, ErrNotProven, false},
		{"somebody changes the ID on the way", func(w http.ResponseWriter, r *http.Request) {
			rec := httptest.NewRecorder()
			knows(madeUpLogin)(rec, r)
			_, _ = w.Write(bytes.Replace(rec.Body.Bytes(), []byte("novad"), []byte("other"), 1))
		}, ErrNotProven, false},
		{"it makes one up", says(http.StatusOK, `{"hostId":"novad","proof":"bWFkZSB1cA=="}`), ErrNotProven, false},
		{"a page", says(http.StatusOK, "<html>sign in</html>"), ErrNotProven, false},
		{"an old novad", mux.ServeHTTP, ErrNoLoginProof, false},
		{"a proxy that doesn't find it", says(http.StatusNotFound, "no such sandbox"), nil, true},
		{"a proxy that can't reach it", says(http.StatusBadGateway, "404 page not found"), nil, true},
		{"a proxy that wants a login", says(http.StatusUnauthorized, "unauthorized"), nil, true},
		{"a redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		}, nil, true},
		{"nobody", nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				var q loginQuestion
				if err := json.Unmarshal(raw, &q); err != nil || len(q.Nonce) != 32 {
					t.Errorf("question %s: %v", raw, err)
				}
				for _, before := range nonces {
					if bytes.Equal(before, q.Nonce) {
						t.Error("a random value was used twice")
					}
				}
				nonces = append(nonces, q.Nonce)
				if sent := string(raw) + r.URL.String(); strings.Contains(sent, madeUpLogin) || strings.Contains(sent, HashToken(madeUpLogin)) || r.Header.Get("Authorization") != "" {
					t.Errorf("the question has the login: %s", sent)
				}
				r.Body = io.NopCloser(bytes.NewReader(raw))
				rec := httptest.NewRecorder()
				tc.serve(rec, r)
				if tc.want == nil && !tc.other {
					earlier = bytes.Clone(rec.Body.Bytes())
				}
				for k, v := range rec.Header() {
					w.Header()[k] = v
				}
				w.WriteHeader(rec.Code)
				_, _ = w.Write(rec.Body.Bytes())
			}))
			defer srv.Close()
			if tc.serve == nil {
				srv.Close()
			}
			id, err := AskLoginProof(t.Context(), srv.Client(), srv.URL+"/", map[string]string{"Cookie": "made-up"}, madeUpLogin)
			known := errors.Is(err, ErrNoLoginProof) || errors.Is(err, ErrLoginUnknown) || errors.Is(err, ErrNotProven)
			if tc.other && (err == nil || known) || !tc.other && (!errors.Is(err, tc.want) || (id == "novad") != (tc.want == nil)) {
				t.Errorf("%q, %v", id, err)
			}
		})
	}
}

func TestAnswerLoginProofLimitsTheQuestion(t *testing.T) {
	question := func(login string, nonce int) string {
		raw, _ := json.Marshal(loginQuestion{login, make([]byte, nonce)})
		return string(raw)
	}
	id := LoginID(HashToken(madeUpLogin))
	for body, want := range map[string]int{
		question(id, 32):                        http.StatusOK,
		question(id, 31):                        http.StatusBadRequest,
		question(id, 33):                        http.StatusBadRequest,
		question(strings.Repeat("a", 2000), 32): http.StatusBadRequest,
		"":                                      http.StatusBadRequest,
	} {
		rec := httptest.NewRecorder()
		knows(madeUpLogin)(rec, httptest.NewRequest(http.MethodPost, LoginProofPath, strings.NewReader(body)))
		if rec.Code != want || (want == http.StatusOK) != strings.Contains(rec.Body.String(), "proof") {
			t.Errorf("%.60s: %d %s, want %d", body, rec.Code, rec.Body, want)
		}
	}
}
