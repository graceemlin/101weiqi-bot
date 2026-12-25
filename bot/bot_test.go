package bot

import (
	"net/http"
	"testing"
	"time"
)

func TestNew_DefaultTransportIdleConns(t *testing.T) {
	origDT, ok := http.DefaultTransport.(*http.Transport)
	if !ok || origDT == nil {
		t.Fatalf("http.DefaultTransport = %T, want non-nil *http.Transport", http.DefaultTransport)
	}
	origMaxIdlePerHost := origDT.MaxIdleConnsPerHost
	origMaxIdle := origDT.MaxIdleConns
	origMaxConnsPerHost := origDT.MaxConnsPerHost

	b, err := New(Config{})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if b.client == nil {
		t.Fatal("b.client = nil, want non-nil *http.Client")
	}
	if b.client.Jar == nil {
		t.Error("b.client.Jar = nil, want initialized cookie jar")
	}

	tr, ok := b.client.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatalf("b.client.Transport = %T, want non-nil *http.Transport", b.client.Transport)
	}
	if tr == origDT {
		t.Fatal("b.client.Transport aliases http.DefaultTransport, want cloned transport")
	}
	if tr.MaxIdleConnsPerHost < numSkillTestLevels {
		t.Errorf("MaxIdleConnsPerHost = %d, want >= %d", tr.MaxIdleConnsPerHost, numSkillTestLevels)
	}
	if tr.MaxIdleConns != 0 && tr.MaxIdleConns < tr.MaxIdleConnsPerHost {
		t.Errorf("MaxIdleConns = %d, want 0 or >= MaxIdleConnsPerHost (%d)", tr.MaxIdleConns, tr.MaxIdleConnsPerHost)
	}
	if tr.MaxConnsPerHost != origMaxConnsPerHost {
		t.Errorf("MaxConnsPerHost = %d, want unchanged %d", tr.MaxConnsPerHost, origMaxConnsPerHost)
	}

	// Verify global http.DefaultTransport was not modified.
	if origDT.MaxIdleConnsPerHost != origMaxIdlePerHost {
		t.Errorf("http.DefaultTransport.MaxIdleConnsPerHost mutated to %d, want %d", origDT.MaxIdleConnsPerHost, origMaxIdlePerHost)
	}
	if origDT.MaxIdleConns != origMaxIdle {
		t.Errorf("http.DefaultTransport.MaxIdleConns mutated to %d, want %d", origDT.MaxIdleConns, origMaxIdle)
	}
	if origDT.MaxConnsPerHost != origMaxConnsPerHost {
		t.Errorf("http.DefaultTransport.MaxConnsPerHost mutated to %d, want %d", origDT.MaxConnsPerHost, origMaxConnsPerHost)
	}

	cases := []struct {
		name               string
		baseMaxIdlePerHost int
		baseMaxIdle        int
		wantMaxIdlePerHost int
		wantMaxIdle        int
	}{
		{
			name:               "preserves higher MaxIdleConnsPerHost",
			baseMaxIdlePerHost: numSkillTestLevels + 10,
			baseMaxIdle:        100,
			wantMaxIdlePerHost: numSkillTestLevels + 10,
			wantMaxIdle:        100,
		},
		{
			name:               "raises positive MaxIdleConns to match numSkillTestLevels",
			baseMaxIdlePerHost: 2,
			baseMaxIdle:        5,
			wantMaxIdlePerHost: numSkillTestLevels,
			wantMaxIdle:        numSkillTestLevels,
		},
		{
			name:               "raises positive MaxIdleConns to match higher MaxIdleConnsPerHost",
			baseMaxIdlePerHost: numSkillTestLevels + 5,
			baseMaxIdle:        10,
			wantMaxIdlePerHost: numSkillTestLevels + 5,
			wantMaxIdle:        numSkillTestLevels + 5,
		},
		{
			name:               "preserves unlimited MaxIdleConns",
			baseMaxIdlePerHost: 2,
			baseMaxIdle:        0,
			wantMaxIdlePerHost: numSkillTestLevels,
			wantMaxIdle:        0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			saved := http.DefaultTransport
			t.Cleanup(func() {
				http.DefaultTransport = saved
			})

			base := &http.Transport{
				MaxIdleConnsPerHost: tc.baseMaxIdlePerHost,
				MaxIdleConns:        tc.baseMaxIdle,
			}
			http.DefaultTransport = base

			b, err := New(Config{})
			if err != nil {
				t.Fatalf("New(): %v", err)
			}
			got, ok := b.client.Transport.(*http.Transport)
			if !ok || got == nil {
				t.Fatalf("b.client.Transport = %T, want non-nil *http.Transport", b.client.Transport)
			}
			if got == base {
				t.Fatal("b.client.Transport aliases base transport, want clone")
			}
			if got.MaxIdleConnsPerHost != tc.wantMaxIdlePerHost {
				t.Errorf("MaxIdleConnsPerHost = %d, want %d", got.MaxIdleConnsPerHost, tc.wantMaxIdlePerHost)
			}
			if got.MaxIdleConns != tc.wantMaxIdle {
				t.Errorf("MaxIdleConns = %d, want %d", got.MaxIdleConns, tc.wantMaxIdle)
			}
			if got.MaxConnsPerHost != 0 {
				t.Errorf("MaxConnsPerHost = %d, want 0", got.MaxConnsPerHost)
			}
			if base.MaxIdleConnsPerHost != tc.baseMaxIdlePerHost || base.MaxIdleConns != tc.baseMaxIdle {
				t.Errorf("base transport mutated: perHost=%d maxIdle=%d, want perHost=%d maxIdle=%d",
					base.MaxIdleConnsPerHost, base.MaxIdleConns, tc.baseMaxIdlePerHost, tc.baseMaxIdle)
			}
		})
	}
}

func TestNew_PreservesCustomHTTPClient(t *testing.T) {
	t.Run("nil transport", func(t *testing.T) {
		customClient := &http.Client{Timeout: 5 * time.Second}
		b, err := New(Config{HTTPClient: customClient})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		if b.client != customClient {
			t.Fatal("b.client does not match caller-supplied HTTPClient")
		}
		if b.client.Transport != nil {
			t.Errorf("b.client.Transport = %#v, want nil", b.client.Transport)
		}
		if b.client.Jar != nil {
			t.Errorf("b.client.Jar = %#v, want nil", b.client.Jar)
		}
		if b.client.Timeout != 5*time.Second {
			t.Errorf("b.client.Timeout = %v, want 5s", b.client.Timeout)
		}
	})

	t.Run("custom transport", func(t *testing.T) {
		customTransport := &http.Transport{
			MaxIdleConnsPerHost: 2,
			MaxIdleConns:        4,
		}
		customClient := &http.Client{
			Transport: customTransport,
			Timeout:   7 * time.Second,
		}
		b, err := New(Config{HTTPClient: customClient})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		if b.client != customClient {
			t.Fatal("b.client does not match caller-supplied HTTPClient")
		}
		if b.client.Transport != customTransport {
			t.Fatal("b.client.Transport does not match caller-supplied Transport")
		}
		if customTransport.MaxIdleConnsPerHost != 2 || customTransport.MaxIdleConns != 4 {
			t.Errorf("customTransport mutated: perHost=%d maxIdle=%d, want perHost=2 maxIdle=4",
				customTransport.MaxIdleConnsPerHost, customTransport.MaxIdleConns)
		}
	})
}

func TestNew_NonStandardDefaultTransport(t *testing.T) {
	cases := []struct {
		name      string
		transport http.RoundTripper
	}{
		{
			name:      "nil DefaultTransport",
			transport: nil,
		},
		{
			name:      "typed nil *http.Transport",
			transport: (*http.Transport)(nil),
		},
		{
			name: "custom RoundTripper",
			transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, nil
			}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			saved := http.DefaultTransport
			t.Cleanup(func() {
				http.DefaultTransport = saved
			})
			http.DefaultTransport = tc.transport

			b, err := New(Config{})
			if err != nil {
				t.Fatalf("New(): %v", err)
			}
			if b.client == nil {
				t.Fatal("b.client = nil, want non-nil *http.Client")
			}
			if b.client.Jar == nil {
				t.Error("b.client.Jar = nil, want initialized cookie jar")
			}
			if b.client.Timeout != defaultHTTPTimeout {
				t.Errorf("b.client.Timeout = %v, want %v", b.client.Timeout, defaultHTTPTimeout)
			}
			if b.client.Transport != nil {
				t.Errorf("b.client.Transport = %#v (%T), want nil", b.client.Transport, b.client.Transport)
			}
		})
	}
}
