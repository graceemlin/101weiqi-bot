package bot

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// Username is the 101weiqi account username.
var Username string

// Password is the 101weiqi account password.
var Password string

func login() error {
	if client == nil {
		return errors.New("HTTP client is not initialized")
	}

	// GET login page
	response, err := client.Get(LoginURL)
	if err != nil {
		return fmt.Errorf("fetching login page: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, response.Body)
		return fmt.Errorf("login page returned status %d %s", response.StatusCode, response.Status)
	}

	// find csrftoken
	csrfToken := findCookieValue(response, "csrftoken")
	if csrfToken == "" {
		return errors.New("csrftoken not found on the login page")
	}

	// parse login page HTML
	htmlDocument, err := goquery.NewDocumentFromReader(response.Body)
	if err != nil {
		return fmt.Errorf("parsing login HTML: %w", err)
	}

	// extract the csrfmiddlewaretoken
	csrfMiddlewareToken, found := htmlDocument.Find("[name=csrfmiddlewaretoken]").Attr("value")
	if !found {
		return errors.New("could not find csrfmiddlewaretoken on login page")
	}

	// create form data for login POST
	formData := url.Values{
		"csrfmiddlewaretoken": {csrfMiddlewareToken},
		"username":            {Username},
		"password":            {Password},
	}

	// construct login POST request
	loginRequest, err := http.NewRequest(http.MethodPost, LoginWQURL, strings.NewReader(formData.Encode()))
	if err != nil {
		return fmt.Errorf("creating login POST request: %w", err)
	}

	loginRequest.Header.Set("Accept", "application/json, text/plain, */*")
	loginRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginRequest.Header.Set("Origin", "https://www.101weiqi.com")
	loginRequest.Header.Set("Referer", "https://www.101weiqi.com/login/")
	loginRequest.Header.Set("X-Requested-With", "XMLHttpRequest")

	// send login POST request
	loginResponse, err := client.Do(loginRequest)
	if err != nil {
		return fmt.Errorf("login POST request failed: %w", err)
	}
	defer loginResponse.Body.Close()
	_, _ = io.Copy(io.Discard, loginResponse.Body)

	if findCookieValue(loginResponse, "sessionid") == "" {
		return errors.New("failed to login: sessionid cookie not received (possible throttle on POSTs from this account)")
	}

	fmt.Println("Successfully logged in!")
	return nil
}
