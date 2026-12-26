package bot

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

var errSessionExpired = errors.New("101weiqi session expired")

func formatHTTPStatus(code int, status string) string {
	if status != "" {
		return status
	}
	if text := http.StatusText(code); text != "" {
		return fmt.Sprintf("%d %s", code, text)
	}
	return strconv.Itoa(code)
}

func isSessionExpiredStatus(statusCode int) bool {
	return statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden
}

// responseChainCookie reads a non-empty cookie from HTTP responses in this
// request chain and never falls back to the client cookie jar.
func responseChainCookie(resp *http.Response, name string) *http.Cookie {
	for cur := resp; cur != nil; {
		for _, cookie := range cur.Cookies() {
			if cookie.Name == name && cookie.Value != "" {
				return cookie
			}
		}
		if cur.Request == nil {
			break
		}
		cur = cur.Request.Response
	}
	return nil
}

const (
	maxErrorDrainBytes      = 64 << 10
	maxLoginBodyBytes       = 4 << 20
	maxProfileBodyBytes     = 8 << 20
	maxFriendBodyBytes      = 2 << 20
	maxLeaderboardBodyBytes = 32 << 20
)

func drainBody(r io.Reader) {
	if r == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(r, maxErrorDrainBytes))
}

func readBodyLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response body exceeds %d-byte limit", limit)
	}
	return data, nil
}

func originForURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func normalizeURLPath(rawPath string) string {
	trimmed := strings.TrimRight(rawPath, "/")
	if trimmed == "" {
		return "/"
	}
	return trimmed
}

func (b *Bot) configuredLoginPaths() (string, string) {
	loginRaw := b.cfg.LoginURL
	if loginRaw == "" {
		loginRaw = defaultLoginURL
	}
	loginWQRaw := b.cfg.LoginWQURL
	if loginWQRaw == "" {
		loginWQRaw = defaultLoginWQURL
	}

	var loginPath, loginWQPath string
	if u, err := url.Parse(loginRaw); err == nil && u.Path != "" {
		if p := normalizeURLPath(u.Path); p != "/" {
			loginPath = p
		}
	}
	if u, err := url.Parse(loginWQRaw); err == nil && u.Path != "" {
		if p := normalizeURLPath(u.Path); p != "/" {
			loginWQPath = p
		}
	}
	return loginPath, loginWQPath
}

func (b *Bot) isLoginPath(rawPath string) bool {
	if rawPath == "" {
		return false
	}
	normalized := normalizeURLPath(rawPath)
	loginPath, loginWQPath := b.configuredLoginPaths()
	return (loginPath != "" && normalized == loginPath) || (loginWQPath != "" && normalized == loginWQPath)
}

func (b *Bot) isLoginRedirect(resp *http.Response) bool {
	if resp == nil || resp.Request == nil || resp.Request.URL == nil {
		return false
	}
	return b.isLoginPath(resp.Request.URL.Path)
}

func (b *Bot) isHTMLLoginPage(resp *http.Response, body []byte) bool {
	if resp == nil {
		return false
	}
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(contentType, "text/html") {
		return false
	}
	if !bytes.Contains(body, []byte("csrfmiddlewaretoken")) {
		return false
	}
	loginPath, loginWQPath := b.configuredLoginPaths()
	return (loginPath != "" && bytes.Contains(body, []byte(loginPath))) ||
		(loginWQPath != "" && bytes.Contains(body, []byte(loginWQPath)))
}
