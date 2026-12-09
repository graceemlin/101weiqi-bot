package bot

import (
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// Username is the 101weiqi account username.
var Username string

// Password is the 101weiqi account password.
var Password string

func login() {
	// GET login page
	response, err := client.Get(LoginURL)
	if err != nil {
		log.Fatal("Error fetching login page:", err)
	}
	defer response.Body.Close()

	// find csrftoken
	var csrfToken string
	for _, cookie := range response.Cookies() {
		if cookie.Name == "csrftoken" {
			csrfToken = cookie.Value
		}
	}

	if csrfToken == "" {
		log.Fatal("csrftoken not found on the login page.", nil)
		return
	}

	// parse login page HTML
	htmlDocument, err := goquery.NewDocumentFromReader(response.Body)
	if err != nil {
		log.Fatal("Error parsing login HTML:", err)
		return
	}

	// extract the csrfmiddlewaretoken
	csrfMiddlewareToken, found := htmlDocument.Find("[name=csrfmiddlewaretoken]").Attr("value")
	if !found {
		log.Fatal("Could not find csrfmiddlewaretoken on login page.")
		return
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
		log.Fatal("Error creating login POST request:", err)
	}

	loginRequest.Header.Set("Accept", "application/json, text/plain, */*")
	loginRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginRequest.Header.Set("Origin", "https://www.101weiqi.com")
	loginRequest.Header.Set("Referer", "https://www.101weiqi.com/login/")
	loginRequest.Header.Set("X-Requested-With", "XMLHttpRequest")

	// send login POST request
	loginResponse, err := client.Do(loginRequest)
	if err != nil {
		log.Fatal("Login POST request failed.", nil)
	}
	defer loginResponse.Body.Close()

	loginSuccessful := false
	for _, cookie := range loginResponse.Cookies() {
		if cookie.Name == "sessionid" {
			loginSuccessful = true
		}
	}

	if loginSuccessful {
		fmt.Println("Successfully logged in!")
	} else {
		log.Fatal("Failed to login. Possible throttle on POSTs from this account.")
	}
}
