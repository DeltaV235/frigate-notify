package util

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

var AppUserAgent string
var HTTPTimeout int
var HTTPMaxAttempts int

// buildParams creates an escaped param string from a slice
func BuildHTTPParams(params ...map[string]string) string {
	paramList := url.Values{}
	if len(params) > 0 {
		for _, h := range params {
			for k, v := range h {
				paramList.Add(k, v)
			}
		}
	}
	return "?" + paramList.Encode()
}

func setUserAgent(req *http.Request) *http.Request {
	req.Header.Add("User-Agent", AppUserAgent)
	return req
}

// sensitiveFields are redacted from HTTP bodies before they are written to the log
var sensitiveFields = []string{"app_secret", "tenant_access_token", "password", "token", "secret", "userkey"}

// contentType returns the Content-Type of the supplied headers, if any
func contentType(headers []map[string]string) string {
	for _, h := range headers {
		for k, v := range h {
			if strings.EqualFold(k, "Content-Type") {
				return v
			}
		}
	}
	return ""
}

// redactBody replaces the values of credential fields in a JSON body, so that
// secrets do not end up in log files when running at trace level
func redactBody(body []byte) []byte {
	if !json.Valid(body) {
		return body
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return body
	}
	redacted := false
	for key := range payload {
		for _, field := range sensitiveFields {
			if strings.EqualFold(key, field) {
				payload[key] = json.RawMessage(`"--secret removed--"`)
				redacted = true
				break
			}
		}
	}
	if !redacted {
		return body
	}
	output, err := json.Marshal(payload)
	if err != nil {
		return body
	}
	return output
}

// ErrResponseTooLarge reports that a response exceeded the limit passed to HTTPGetLimited
var ErrResponseTooLarge = errors.New("response exceeds configured size limit")

// HTTPGet is a simple HTTP client function to return page body
func HTTPGet(url string, insecure bool, params string, headers ...map[string]string) ([]byte, error) {
	return httpGet(url, insecure, params, 0, headers...)
}

// HTTPGetLimited is HTTPGet, refusing to read more than maxBytes into memory.
//
// Frigate streams generated clips as it produces them, so neither a HEAD request
// nor a Range request can report the size up front - the only way to bound memory
// is to stop reading. Callers get ErrResponseTooLarge when the limit is hit.
func HTTPGetLimited(url string, insecure bool, params string, maxBytes int64, headers ...map[string]string) ([]byte, error) {
	return httpGet(url, insecure, params, maxBytes, headers...)
}

func httpGet(url string, insecure bool, params string, maxBytes int64, headers ...map[string]string) ([]byte, error) {
	// Append HTTP params if any
	if len(params) > 0 {
		url = url + params
	}

	// New HTTP Client
	client := &http.Client{
		Timeout: time.Duration(HTTPTimeout) * time.Second,
		Jar:     cookies,
	}

	// Ignore SSL verification if set
	if insecure {
		client.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	}

	// Set auth cookies if Frigate request & auth is enabled
	if strings.HasPrefix(url, FrigateServer) && AuthEnabled {
		// `/api/profile` is used to check token validity, so skip auth check
		if !strings.HasSuffix(url, "/api/profile") {
			if err := checkFrigateAuth(); err != nil {
				return nil, err
			}
		}
	}

	// Setup new HTTP Request
	req, err := http.NewRequest(http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}

	// Add headers
	if len(headers) > 0 {
		for _, h := range headers {
			for k, v := range h {
				req.Header.Add(k, v)
			}
		}
	}
	// Set User Agent
	setUserAgent(req)

	// Remove authorization header value for logging
	var logheaders []map[string]string
	for _, h := range headers {
		for k := range h {
			if strings.ToLower(k) == "authorization" {
				modifiedHeader := make(map[string]string)
				modifiedHeader[k] = "--secret removed--"
				logheaders = append(logheaders, modifiedHeader)
			} else {
				logheaders = append(logheaders, h)
			}
		}
	}

	// Send HTTP GET
	log.Trace().
		Str("url", url).
		Interface("headers", logheaders).
		Bool("insecure", insecure).
		Msg("HTTP GET")
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()

	// Read response body, stopping once the caller's limit is passed
	// One extra byte is read so an oversized response can be told apart from one
	// which merely happens to be exactly at the limit
	reader := io.Reader(response.Body)
	if maxBytes > 0 {
		reader = io.LimitReader(response.Body, maxBytes+1)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if maxBytes > 0 && int64(len(body)) > maxBytes {
		log.Debug().
			Str("url", url).
			Int64("max_bytes", maxBytes).
			Msg("Response exceeded the size limit, stopped reading")
		return nil, ErrResponseTooLarge
	}

	// Skip logging contents of media responses
	// Some endpoints (ex. review previews & clips) cannot be told apart by URL alone,
	// so fall back to the response content type
	contentType := response.Header.Get("Content-Type")
	if strings.Contains(url, "snapshot.jpg") ||
		strings.HasPrefix(contentType, "image/") ||
		strings.HasPrefix(contentType, "video/") {
		log.Trace().
			Int64("content_length", response.ContentLength).
			Int("status_code", response.StatusCode).
			Msg("HTTP Response")
	} else {
		if json.Valid(body) {
			log.Trace().
				RawJSON("body", redactBody(body)).
				Int("status_code", response.StatusCode).
				Msg("HTTP Response")
		} else {
			log.Trace().
				Str("body", string(body)).
				Int("status_code", response.StatusCode).
				Msg("HTTP Response")
		}
	}

	if response.StatusCode != 200 {
		return nil, errors.New(strconv.Itoa(response.StatusCode))
	}

	return body, nil
}

// HTTPPost performs an HTTP POST to the target URL
// and includes auth parameters, ignoring certificates, etc
func HTTPPost(url string, insecure bool, payload []byte, params string, headers ...map[string]string) ([]byte, error) {
	return HTTPSend(http.MethodPost, url, insecure, payload, params, headers...)
}

// HTTPPatch performs an HTTP PATCH to the target URL
func HTTPPatch(url string, insecure bool, payload []byte, params string, headers ...map[string]string) ([]byte, error) {
	return HTTPSend(http.MethodPatch, url, insecure, payload, params, headers...)
}

// HTTPDelete performs an HTTP DELETE to the target URL
func HTTPDelete(url string, insecure bool, payload []byte, params string, headers ...map[string]string) ([]byte, error) {
	return HTTPSend(http.MethodDelete, url, insecure, payload, params, headers...)
}

// HTTPSend performs an HTTP request with retries and optional authentication.
func HTTPSend(method string, url string, insecure bool, payload []byte, params string, headers ...map[string]string) ([]byte, error) {
	// Append HTTP params if any
	if len(params) > 0 {
		url = url + params
	}

	// New HTTP Client
	client := http.Client{Timeout: time.Duration(HTTPTimeout) * time.Second, Jar: cookies}

	// Ignore SSL verification if set
	if insecure {
		client.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	}
	// Frigate's export API uses the same login cookie as its read APIs. Keeping
	// this conditional on the configured server leaves third-party POSTs alone.
	if strings.HasPrefix(url, FrigateServer) && AuthEnabled {
		if err := checkFrigateAuth(); err != nil {
			return nil, err
		}
	}

	var response *http.Response
	retry := 1
	for retry <= 6 {
		// Setup new HTTP Request
		req, err := http.NewRequest(method, url, bytes.NewBuffer(payload))
		if err != nil {
			return nil, err
		}

		// Add headers
		if len(headers) > 0 {
			for _, h := range headers {
				for k, v := range h {
					req.Header.Add(k, v)
				}
			}
		}
		// Set User Agent
		setUserAgent(req)

		// Remove authorization header value for logging
		var logheaders []map[string]string
		for _, h := range headers {
			for k := range h {
				if strings.ToLower(k) == "authorization" {
					modifiedHeader := make(map[string]string)
					modifiedHeader[k] = "--secret removed--"
					logheaders = append(logheaders, modifiedHeader)
				} else {
					logheaders = append(logheaders, h)
				}
			}
		}

		// Send HTTP request
		if json.Valid(payload) {
			log.Trace().
				Str("url", url).
				Interface("headers", logheaders).
				RawJSON("body", redactBody(payload)).
				Bool("insecure", insecure).
				Msg("HTTP " + method)
		} else if strings.HasPrefix(contentType(headers), "multipart/") {
			// Uploads can be tens of MB - log the size rather than the contents
			log.Trace().
				Str("url", url).
				Interface("headers", logheaders).
				Int("content_length", len(payload)).
				Bool("insecure", insecure).
				Msg("HTTP " + method)
		} else {
			log.Trace().
				Str("url", url).
				Interface("headers", logheaders).
				Interface("body", payload).
				Bool("insecure", insecure).
				Msg("HTTP " + method)
		}

		response, err = client.Do(req)
		if err == nil {
			break
		} else {
			if retry == HTTPMaxAttempts {
				log.Warn().
					Int("attempt", retry).
					Int("max_tries", HTTPMaxAttempts).
					Err(err).
					Msg("HTTP Request failed, retries exceeded")
				return nil, err
			}
			log.Warn().
				Int("attempt", retry).
				Int("max_tries", HTTPMaxAttempts).
				Err(err).
				Msg("HTTP Request failed, retrying in 2 seconds...")
			retry += 1
			time.Sleep(2 * time.Second)
		}
	}

	// A configured retry limit above the loop bound exits without a response
	if response == nil {
		return nil, errors.New("HTTP request failed, retry limit exceeds max attempts")
	}
	defer response.Body.Close()

	// Read response body
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}

	log.Trace().
		RawJSON("body", redactBody(body)).
		Int("status_code", response.StatusCode).
		Msg("HTTP Response")

	// Check status codes
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return body, fmt.Errorf("failed to send request, got status code %v", response.StatusCode)
	}

	return body, nil
}
