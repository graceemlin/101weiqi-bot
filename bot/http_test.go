package bot

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func gzipBytes(t *testing.T, raw string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write([]byte(raw)); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestReadBodyLimited(t *testing.T) {
	got, err := readBodyLimited(strings.NewReader("12345"), 5)
	if err != nil {
		t.Fatalf("readBodyLimited at exact limit: %v", err)
	}
	if string(got) != "12345" {
		t.Errorf("got %q, want %q", string(got), "12345")
	}

	if _, err := readBodyLimited(strings.NewReader("123456"), 5); err == nil {
		t.Fatal("expected overflow error when body exceeds limit")
	}
}

func TestFormatHTTPStatus(t *testing.T) {
	tests := []struct {
		name   string
		code   int
		status string
		want   string
	}{
		{"uses non-empty status", http.StatusNotFound, "404 Not Found", "404 Not Found"},
		{"preserves custom status text", http.StatusServiceUnavailable, "503 Custom", "503 Custom"},
		{"falls back to standard text", http.StatusNotFound, "", "404 Not Found"},
		{"falls back to code when text is empty", 599, "", "599"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatHTTPStatus(tc.code, tc.status); got != tc.want {
				t.Errorf("formatHTTPStatus(%d, %q) = %q, want %q", tc.code, tc.status, got, tc.want)
			}
		})
	}

	t.Run("fetchProfilePage does not repeat status code", func(t *testing.T) {
		for _, status := range []string{"404 Not Found", ""} {
			b, err := New(Config{
				ProfileURL: "http://example.test/u/",
				HTTPClient: &http.Client{
					Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
						return &http.Response{
							StatusCode: http.StatusNotFound,
							Status:     status,
							Request:    req,
							Body:       io.NopCloser(strings.NewReader("")),
							Header:     make(http.Header),
						}, nil
					}),
				},
			})
			if err != nil {
				t.Fatalf("New(): %v", err)
			}
			_, err = b.fetchProfilePage(context.Background(), "ghost")
			if err == nil {
				t.Fatal("fetchProfilePage() error = nil, want 404 error")
			}
			if !strings.Contains(err.Error(), "404 Not Found") || strings.Contains(err.Error(), "404 404") {
				t.Errorf("status=%q error = %q, want single 404 Not Found", status, err.Error())
			}
		}
	})
}

func TestFriendWithCSRF_HeadersAndResponseValidation(t *testing.T) {
	page := profilePage{
		userID:                 "101",
		csrfToken:              "csrf-1",
		csrfMiddlewareToken:    "mid-1",
		hasCSRFMiddlewareToken: true,
	}

	t.Run("derives Origin and Referer and lets Go decode gzip", func(t *testing.T) {
		var gotOrigin, gotReferer, gotAcceptEncoding string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotOrigin = r.Header.Get("Origin")
			gotReferer = r.Header.Get("Referer")
			gotAcceptEncoding = r.Header.Get("Accept-Encoding")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(gzipBytes(t, `{}`))
		}))
		defer srv.Close()

		b, err := New(Config{
			AttentionURL: srv.URL + "/attionuser/",
			LoginURL:     srv.URL + "/login/",
			LoginWQURL:   srv.URL + "/wq/login/",
			HTTPClient:   srv.Client(),
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		if err := b.friendWithCSRF(context.Background(), ActionAddFriend, "alice", "101", page); err != nil {
			t.Fatalf("friendWithCSRF() unexpected error: %v", err)
		}
		if gotOrigin != srv.URL {
			t.Errorf("Origin = %q, want %q", gotOrigin, srv.URL)
		}
		if gotReferer != srv.URL+"/" {
			t.Errorf("Referer = %q, want %q", gotReferer, srv.URL+"/")
		}
		if strings.Contains(gotAcceptEncoding, "zstd") || strings.Contains(gotAcceptEncoding, "br") {
			t.Errorf("Accept-Encoding = %q, want Go default gzip only", gotAcceptEncoding)
		}
	})

	t.Run("rejects redirect to login path", func(t *testing.T) {
		for _, target := range []string{"/login/", "/wq/login/"} {
			t.Run(target, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/attionuser/" {
						http.Redirect(w, r, target, http.StatusFound)
						return
					}
					w.WriteHeader(http.StatusOK)
				}))
				defer srv.Close()

				b, err := New(Config{
					AttentionURL: srv.URL + "/attionuser/",
					LoginURL:     srv.URL + "/login/",
					LoginWQURL:   srv.URL + "/wq/login/",
					HTTPClient:   srv.Client(),
				})
				if err != nil {
					t.Fatalf("New(): %v", err)
				}

				err = b.friendWithCSRF(context.Background(), ActionAddFriend, "alice", "101", page)
				if err == nil || !strings.Contains(err.Error(), "login page") {
					t.Fatalf("friendWithCSRF() error = %v, want login redirect error", err)
				}
			})
		}
	})

	t.Run("rejects gzipped HTML login page", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			html := `<form action="/wq/login/"><input name="csrfmiddlewaretoken" value="tok"></form>`
			_, _ = w.Write(gzipBytes(t, html))
		}))
		defer srv.Close()

		b, err := New(Config{
			AttentionURL: srv.URL + "/attionuser/",
			LoginURL:     srv.URL + "/login/",
			LoginWQURL:   srv.URL + "/wq/login/",
			HTTPClient:   srv.Client(),
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		err = b.friendWithCSRF(context.Background(), ActionAddFriend, "alice", "101", page)
		if err == nil || !strings.Contains(err.Error(), "HTML login page") {
			t.Fatalf("friendWithCSRF() error = %v, want HTML login page error", err)
		}
	})
}

func TestLogin_DerivesOriginAndReferer(t *testing.T) {
	var gotOrigin, gotReferer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/":
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
			fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-1">`)
		case "/wq/login/":
			gotOrigin = r.Header.Get("Origin")
			gotReferer = r.Header.Get("Referer")
			http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "sess-1", Path: "/"})
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b, err := New(Config{
		Username:   "bot",
		Password:   "pass",
		LoginURL:   srv.URL + "/login/",
		LoginWQURL: srv.URL + "/wq/login/",
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	if err := b.login(context.Background()); err != nil {
		t.Fatalf("login() unexpected error: %v", err)
	}
	if gotOrigin != srv.URL {
		t.Errorf("Origin = %q, want %q", gotOrigin, srv.URL)
	}
	if gotReferer != srv.URL+"/login/" {
		t.Errorf("Referer = %q, want %q", gotReferer, srv.URL+"/login/")
	}
}

func TestFetchLeaderboard_RejectsLoginRedirectAndEmptyBody(t *testing.T) {
	t.Run("rejects redirect to login without caching", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/guan/pop/") {
				http.Redirect(w, r, "/login/", http.StatusFound)
				return
			}
			fmt.Fprint(w, `<form action="/wq/login/"><input name="csrfmiddlewaretoken" value="x"></form>`)
		}))
		defer srv.Close()

		b, err := New(Config{
			CacheDir:       t.TempDir(),
			LeaderboardURL: srv.URL + "/guan/pop/",
			LoginURL:       srv.URL + "/login/",
			LoginWQURL:     srv.URL + "/wq/login/",
			HTTPClient:     srv.Client(),
		})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		if _, err := b.fetchLeaderboard(false, 1); err == nil || !strings.Contains(err.Error(), "login page") {
			t.Fatalf("fetchLeaderboard() error = %v, want login redirect error", err)
		}
		if _, found := b.getLocalLeaderboard(1); found {
			t.Errorf("login redirect response must not be cached")
		}
	})

	t.Run("rejects empty and whitespace bodies without caching", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{"empty", ""},
			{"whitespace only", " \t\r\n "},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprint(w, tc.body)
				}))
				defer srv.Close()

				b := newTestLeaderboardBot(t, srv.Client(), srv.URL+"/guan/pop/")
				if _, err := b.fetchLeaderboard(false, 2); err == nil || !strings.Contains(err.Error(), "empty body") {
					t.Fatalf("fetchLeaderboard() error = %v, want empty body error", err)
				}
				if _, found := b.getLocalLeaderboard(2); found {
					t.Errorf("empty leaderboard body must not be cached")
				}
			})
		}
	})
}
