package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type closeCountingBody struct {
	reader     io.Reader
	closeCalls atomic.Int32
}

func (b *closeCountingBody) Read(p []byte) (int, error) {
	return b.reader.Read(p)
}

func (b *closeCountingBody) Close() error {
	b.closeCalls.Add(1)
	return nil
}

func TestFetchProfilePage(t *testing.T) {
	t.Run("extracts profile ID and CSRF fields without erroring when absent", func(t *testing.T) {
		tests := []struct {
			name     string
			cookie   *http.Cookie
			body     string
			wantPage profilePage
		}{
			{
				name:   "all fields present",
				cookie: &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"},
				body:   `<span class="staruser" userid="42"></span><input name="csrfmiddlewaretoken" value="mid-1">`,
				wantPage: profilePage{
					userID:                 "42",
					csrfToken:              "csrf-1",
					csrfMiddlewareToken:    "mid-1",
					hasCSRFMiddlewareToken: true,
				},
			},
			{
				name:     "both profile ID and CSRF absent",
				body:     `<div>empty profile page</div>`,
				wantPage: profilePage{},
			},
			{
				name:   "empty csrfmiddlewaretoken value still marks token present",
				cookie: &http.Cookie{Name: "csrftoken", Value: "csrf-2", Path: "/"},
				body:   `<span class="staruser" userid="77"></span><input name="csrfmiddlewaretoken" value="">`,
				wantPage: profilePage{
					userID:                 "77",
					csrfToken:              "csrf-2",
					csrfMiddlewareToken:    "",
					hasCSRFMiddlewareToken: true,
				},
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				var gets atomic.Int32
				b := setupHandlerBot(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/u/alice/" {
						http.NotFound(w, r)
						return
					}
					gets.Add(1)
					if tc.cookie != nil {
						http.SetCookie(w, tc.cookie)
					}
					fmt.Fprint(w, tc.body)
				}), true)

				got, err := b.fetchProfilePage(context.Background(), "alice")
				if err != nil {
					t.Fatalf("fetchProfilePage() unexpected error: %v", err)
				}
				if gets.Load() != 1 {
					t.Errorf("GET count = %d, want 1", gets.Load())
				}
				if got != tc.wantPage {
					t.Errorf("fetchProfilePage() = %+v, want %+v", got, tc.wantPage)
				}
			})
		}
	})

	t.Run("non-200 status wraps errProfileNotFound and closes body", func(t *testing.T) {
		body := &closeCountingBody{reader: strings.NewReader("missing")}
		b, err := New(Config{
			ProfileURL: "http://example.test/u/",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusNotFound,
						Status:     "404 Not Found",
						Request:    req,
						Body:       body,
						Header:     make(http.Header),
					}, nil
				}),
			},
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		_, err = b.fetchProfilePage(context.Background(), "ghost")
		if !errors.Is(err, errProfileNotFound) {
			t.Fatalf("fetchProfilePage() error = %v, want wrapping errProfileNotFound", err)
		}
		if body.closeCalls.Load() != 1 {
			t.Errorf("response body Close calls = %d, want 1", body.closeCalls.Load())
		}
	})

	t.Run("closes non-nil response body when Get returns an error", func(t *testing.T) {
		body := &closeCountingBody{reader: strings.NewReader("redirect")}
		redirectErr := errors.New("simulated redirect failure")
		b, err := New(Config{
			ProfileURL: "http://example.test/u/",
			HTTPClient: &http.Client{
				CheckRedirect: func(req *http.Request, via []*http.Request) error {
					return redirectErr
				},
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					header := make(http.Header)
					header.Set("Location", "http://example.test/other")
					return &http.Response{
						StatusCode: http.StatusFound,
						Status:     "302 Found",
						Request:    req,
						Body:       body,
						Header:     header,
					}, nil
				}),
			},
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		_, err = b.fetchProfilePage(context.Background(), "alice")
		if !errors.Is(err, redirectErr) {
			t.Fatalf("fetchProfilePage() error = %v, want wrapping %v", err, redirectErr)
		}
		if body.closeCalls.Load() < 2 {
			t.Errorf("response body Close calls = %d, want at least 2 (client + fetchProfilePage)", body.closeCalls.Load())
		}
	})
}

func TestFriendWithCSRF(t *testing.T) {
	t.Run("friendWithCSRF honors hasCSRFMiddlewareToken for empty value attribute", func(t *testing.T) {
		var friendPosts atomic.Int32
		var formMu sync.Mutex
		var gotUserID, gotAttion, gotCSRF string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/attionuser/" {
				http.NotFound(w, r)
				return
			}
			friendPosts.Add(1)
			if err := r.ParseForm(); err == nil {
				formMu.Lock()
				gotUserID = r.FormValue("userid")
				gotAttion = r.FormValue("attion")
				gotCSRF = r.FormValue("csrfmiddlewaretoken")
				formMu.Unlock()
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		b, err := New(Config{
			AttentionURL: srv.URL + "/attionuser/",
			HTTPClient:   srv.Client(),
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		page := profilePage{
			userID:                 "101",
			csrfToken:              "csrf-1",
			csrfMiddlewareToken:    "",
			hasCSRFMiddlewareToken: true,
		}
		if err := b.friendWithCSRF(context.Background(), "alice", "101", page); err != nil {
			t.Fatalf("friendWithCSRF() unexpected error: %v", err)
		}
		formMu.Lock()
		uid, attion, csrf := gotUserID, gotAttion, gotCSRF
		formMu.Unlock()
		if friendPosts.Load() != 1 || uid != "101" || attion != "1" || csrf != "" {
			t.Errorf("POST count=%d form=(userid=%q, attion=%q, csrf=%q), want 1 and (101, 1, \"\")", friendPosts.Load(), uid, attion, csrf)
		}
	})

	t.Run("closes non-nil response body when Do returns an error", func(t *testing.T) {
		body := &closeCountingBody{reader: strings.NewReader("redirect")}
		redirectErr := errors.New("simulated post redirect failure")
		b, err := New(Config{
			AttentionURL: "http://example.test/attionuser/",
			HTTPClient: &http.Client{
				CheckRedirect: func(req *http.Request, via []*http.Request) error {
					return redirectErr
				},
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					header := make(http.Header)
					header.Set("Location", "http://example.test/other")
					return &http.Response{
						StatusCode: http.StatusFound,
						Status:     "302 Found",
						Request:    req,
						Body:       body,
						Header:     header,
					}, nil
				}),
			},
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		page := profilePage{
			userID:                 "101",
			csrfToken:              "csrf-1",
			csrfMiddlewareToken:    "mid-1",
			hasCSRFMiddlewareToken: true,
		}
		err = b.friendWithCSRF(context.Background(), "alice", "101", page)
		if !errors.Is(err, redirectErr) {
			t.Fatalf("friendWithCSRF() error = %v, want wrapping %v", err, redirectErr)
		}
		if body.closeCalls.Load() < 2 {
			t.Errorf("response body Close calls = %d, want at least 2 (client + friendWithCSRF)", body.closeCalls.Load())
		}
	})
}
