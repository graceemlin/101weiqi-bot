package bot

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestLogin_SuccessAndFailures(t *testing.T) {
	newTestClient := func(t *testing.T) *http.Client {
		t.Helper()
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatalf("cookiejar.New: %v", err)
		}
		return &http.Client{Jar: jar}
	}

	t.Run("success", func(t *testing.T) {
		var gotUser, gotPass, gotToken string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-cookie-1", Path: "/"})
				fmt.Fprint(w, `<form><input name="csrfmiddlewaretoken" value="middleware-123"></form>`)
			case "/wq/login/":
				if err := r.ParseForm(); err != nil {
					http.Error(w, "bad form", http.StatusBadRequest)
					return
				}
				gotUser = r.FormValue("username")
				gotPass = r.FormValue("password")
				gotToken = r.FormValue("csrfmiddlewaretoken")
				http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "sess-xyz", Path: "/"})
				w.WriteHeader(http.StatusOK)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		origClient, origLoginURL, origLoginWQURL, origUser, origPass := client, LoginURL, LoginWQURL, Username, Password
		t.Cleanup(func() {
			client, LoginURL, LoginWQURL, Username, Password = origClient, origLoginURL, origLoginWQURL, origUser, origPass
		})

		client = newTestClient(t)
		LoginURL = srv.URL + "/login/"
		LoginWQURL = srv.URL + "/wq/login/"
		Username = "botuser"
		Password = "botpassword"

		if err := login(); err != nil {
			t.Fatalf("login() returned unexpected error: %v", err)
		}
		if gotUser != "botuser" || gotPass != "botpassword" || gotToken != "middleware-123" {
			t.Errorf("POST form = (%q, %q, %q), want (botuser, botpassword, middleware-123)", gotUser, gotPass, gotToken)
		}
	})

	t.Run("missing csrftoken cookie", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `<form><input name="csrfmiddlewaretoken" value="middleware-123"></form>`)
		}))
		defer srv.Close()

		origClient, origLoginURL := client, LoginURL
		t.Cleanup(func() { client, LoginURL = origClient, origLoginURL })

		client = newTestClient(t)
		LoginURL = srv.URL + "/login/"

		if err := login(); err == nil {
			t.Fatalf("expected error when csrftoken cookie is missing")
		}
	})

	t.Run("missing csrfmiddlewaretoken field", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-cookie-1", Path: "/"})
			fmt.Fprint(w, `<form></form>`)
		}))
		defer srv.Close()

		origClient, origLoginURL := client, LoginURL
		t.Cleanup(func() { client, LoginURL = origClient, origLoginURL })

		client = newTestClient(t)
		LoginURL = srv.URL + "/login/"

		if err := login(); err == nil {
			t.Fatalf("expected error when csrfmiddlewaretoken is missing")
		}
	})

	t.Run("missing sessionid on POST response", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/":
				http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-cookie-1", Path: "/"})
				fmt.Fprint(w, `<form><input name="csrfmiddlewaretoken" value="middleware-123"></form>`)
			case "/wq/login/":
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer srv.Close()

		origClient, origLoginURL, origLoginWQURL := client, LoginURL, LoginWQURL
		t.Cleanup(func() { client, LoginURL, LoginWQURL = origClient, origLoginURL, origLoginWQURL })

		client = newTestClient(t)
		LoginURL = srv.URL + "/login/"
		LoginWQURL = srv.URL + "/wq/login/"

		if err := login(); err == nil {
			t.Fatalf("expected error when sessionid cookie is not returned")
		}
	})
}

func TestEnsureSession_DeduplicatesConcurrentRelogin(t *testing.T) {
	var loginCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/":
			loginCalls.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-1", Path: "/"})
			fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-1">`)
		case "/wq/login/":
			http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "sess-1", Path: "/"})
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	origClient, origHome, origLogin, origLoginWQ := client, HomeURL, LoginURL, LoginWQURL
	t.Cleanup(func() { client, HomeURL, LoginURL, LoginWQURL = origClient, origHome, origLogin, origLoginWQ })

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New: %v", err)
	}
	client = &http.Client{Jar: jar}
	HomeURL = srv.URL + "/home/"
	LoginURL = srv.URL + "/login/"
	LoginWQURL = srv.URL + "/wq/login/"

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := ensureSession(); err != nil {
				t.Errorf("ensureSession() failed: %v", err)
			}
		}()
	}
	wg.Wait()

	if got := loginCalls.Load(); got != 1 {
		t.Errorf("login called %d times, want 1", got)
	}
}

func TestFriend_SuccessAndFailures(t *testing.T) {
	var gotUserID, gotAttion, gotCSRF string
	postStatus := http.StatusOK

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/u/alice/":
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-friend", Path: "/"})
			fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-friend">`)
		case "/u/nocsrf/":
			fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-friend">`)
		case "/attionuser/":
			_ = r.ParseForm()
			gotUserID = r.FormValue("userid")
			gotAttion = r.FormValue("attion")
			gotCSRF = r.FormValue("csrfmiddlewaretoken")
			w.WriteHeader(postStatus)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origClient, origProfileURL, origAttentionURL := client, ProfileURL, AttentionURL
	t.Cleanup(func() { client, ProfileURL, AttentionURL = origClient, origProfileURL, origAttentionURL })

	jar, _ := cookiejar.New(nil)
	client = &http.Client{Jar: jar}
	ProfileURL = srv.URL + "/u/"
	AttentionURL = srv.URL + "/attionuser/"

	if err := friend(ActionAddFriend, "alice", "777"); err != nil {
		t.Fatalf("friend(add) failed: %v", err)
	}
	if gotUserID != "777" || gotAttion != "1" || gotCSRF != "mid-friend" {
		t.Errorf("POST form = (%q, %q, %q), want (777, 1, mid-friend)", gotUserID, gotAttion, gotCSRF)
	}

	if err := friend(ActionUnfriend, "alice", "777"); err != nil {
		t.Fatalf("friend(unfriend) failed: %v", err)
	}
	if gotAttion != "0" {
		t.Errorf("attion for unfriend = %q, want 0", gotAttion)
	}

	if err := friend(ActionAddFriend, "missing", "777"); err == nil {
		t.Errorf("expected error for 404 profile")
	}

	// Fresh cookie jar with no existing csrftoken should fail when page does not set one.
	freshJar, _ := cookiejar.New(nil)
	client = &http.Client{Jar: freshJar}
	if err := friend(ActionAddFriend, "nocsrf", "777"); err == nil {
		t.Errorf("expected error for missing csrftoken")
	}

	postStatus = http.StatusInternalServerError
	if err := friend(ActionAddFriend, "alice", "777"); err == nil {
		t.Errorf("expected error for 500 POST response")
	}
}

func TestGraphCreate_WritesValidPNG(t *testing.T) {
	origHistogramFile := HistogramFile
	t.Cleanup(func() { HistogramFile = origHistogramFile })

	var stats [23]Statistic
	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		if lvl%2 == 0 {
			stats[lvl] = Statistic{Correct: "10", Time: fmt.Sprintf("%d", lvl*10)}
		} else {
			stats[lvl] = Statistic{Correct: "N/A", Time: "N/A"}
		}
	}

	for _, fill := range []FillType{FillStandard, FillWinner, FillLoser} {
		HistogramFile = filepath.Join(t.TempDir(), "sub", fmt.Sprintf("hist_%d.png", fill))
		if err := graphCreate(&stats, "alice", fill); err != nil {
			t.Fatalf("graphCreate(fill=%d): %v", fill, err)
		}
		data, err := os.ReadFile(HistogramFile)
		if err != nil {
			t.Fatalf("reading histogram PNG: %v", err)
		}
		pngMagic := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
		if !bytes.HasPrefix(data, pngMagic) {
			t.Errorf("output file %s is not a valid PNG", HistogramFile)
		}
	}
}

func TestInit_EndToEnd(t *testing.T) {
	resetCacheTestState(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/":
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "csrf-init", Path: "/"})
			fmt.Fprint(w, `<input name="csrfmiddlewaretoken" value="mid-init">`)
		case "/wq/login/":
			http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "sess-init", Path: "/"})
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origClient, origLogin, origLoginWQ, origUser, origPass := client, LoginURL, LoginWQURL, Username, Password
	t.Cleanup(func() {
		client, LoginURL, LoginWQURL, Username, Password = origClient, origLogin, origLoginWQ, origUser, origPass
	})

	tmpDir := t.TempDir()
	CacheDir = filepath.Join(tmpDir, "cache")
	CacheFile = filepath.Join(CacheDir, "friends.txt")
	if err := os.MkdirAll(CacheDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(CacheFile, []byte("alice:42\n"), 0o644); err != nil {
		t.Fatalf("WriteFile friends: %v", err)
	}
	if err := os.WriteFile(filepath.Join(CacheDir, "pop_1.txt"), []byte("level1-board"), 0o644); err != nil {
		t.Fatalf("WriteFile pop_1: %v", err)
	}

	LoginURL = srv.URL + "/login/"
	LoginWQURL = srv.URL + "/wq/login/"
	Username = "bot"
	Password = "secret"

	if err := Init(); err != nil {
		t.Fatalf("Init() failed: %v", err)
	}

	if id, ok := getUserIDFromFriendCache("alice"); !ok || id != "42" {
		t.Errorf("friend cache after Init() = (%q, %v), want (42, true)", id, ok)
	}
	if text, ok := getLocalLeaderboard(1); !ok || text != "level1-board" {
		t.Errorf("skill test cache after Init() = (%q, %v), want (level1-board, true)", text, ok)
	}
}
