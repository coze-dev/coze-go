package coze

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type httpStatusTestBody struct {
	reader     *strings.Reader
	bytesRead  int
	closeCalls int
	readError  error
}

func (b *httpStatusTestBody) Read(p []byte) (int, error) {
	if b.readError != nil {
		return 0, b.readError
	}
	n, err := b.reader.Read(p)
	b.bytesRead += n
	return n, err
}

func (b *httpStatusTestBody) Close() error {
	b.closeCalls++
	return nil
}

func httpStatusTestClient(status int, contentType string, body *httpStatusTestBody, headers http.Header) CozeAPI {
	return NewCozeAPI(NewTokenAuth("fixture-token"), WithBaseURL("https://example.invalid"),
		WithHttpClient(newHTTPClientWithTransport(func(req *http.Request) (*http.Response, error) {
			responseHeaders := http.Header{}
			responseHeaders.Set("Content-Type", contentType)
			responseHeaders.Set(httpLogIDKey, "fixture-request-id")
			for key, values := range headers {
				responseHeaders[key] = values
			}
			return &http.Response{
				StatusCode: status,
				Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
				Header:     responseHeaders,
				Body:       body,
				Request:    req,
			}, nil
		})))
}

func TestHTTPStatusJSONResponseErrors(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		kind       string
		code       int
		message    string
		authCode   AuthErrorCode
		statusText bool
	}{
		{name: "success", status: http.StatusOK, body: `{"code":0,"data":{"user_id":"fixture-user"}}`},
		{name: "success_without_business_code", status: http.StatusOK, body: `{"data":{"user_id":"fixture-user"}}`},
		{name: "another_success_status", status: http.StatusCreated, body: `{"code":0,"data":{"user_id":"fixture-user"}}`},
		{name: "business_error_on_success_status", status: http.StatusOK, body: `{"code":4100,"msg":"fixture API error"}`, kind: "coze", code: 4100, message: "fixture API error"},
		{name: "business_error_on_client_error", status: http.StatusBadRequest, body: `{"code":4100,"msg":"fixture API error"}`, kind: "coze", code: 4100, message: "fixture API error"},
		{name: "business_error_on_server_error", status: http.StatusInternalServerError, body: `{"code":5100,"msg":"fixture API error"}`, kind: "coze", code: 5100, message: "fixture API error"},
		{name: "oauth_error", status: http.StatusUnauthorized, body: `{"error":"invalid_token","error_code":"access_denied","error_message":"fixture auth error"}`, kind: "auth", authCode: AccessDenied, message: "fixture auth error"},
		{name: "client_error_without_business_code", status: http.StatusBadRequest, body: `{"message":"proxy rejected request"}`, kind: "coze", code: http.StatusBadRequest, statusText: true},
		{name: "rate_limit_with_zero_business_code", status: http.StatusTooManyRequests, body: `{"code":0,"msg":"fixture rate limit"}`, kind: "coze", code: http.StatusTooManyRequests, statusText: true},
		{name: "server_error_without_business_code", status: http.StatusInternalServerError, body: `{}`, kind: "coze", code: http.StatusInternalServerError, statusText: true},
		{name: "server_error_with_zero_business_code", status: http.StatusServiceUnavailable, body: `{"code":0,"data":{"user_id":"fixture-user"}}`, kind: "coze", code: http.StatusServiceUnavailable, statusText: true},
		{name: "empty_error_body", status: http.StatusBadRequest, kind: "generic", statusText: true},
		{name: "malformed_json", status: http.StatusBadGateway, body: `{`, kind: "generic", message: "invalid json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &httpStatusTestBody{reader: strings.NewReader(tc.body)}
			client := httpStatusTestClient(tc.status, "application/json; charset=utf-8", body, nil)
			user, err := client.Users.Me(context.Background())
			switch tc.kind {
			case "":
				require.NoError(t, err)
				require.Equal(t, "fixture-user", user.UserID)
			case "coze":
				require.Error(t, err)
				cozeErr, ok := AsCozeError(err)
				require.True(t, ok)
				require.Equal(t, tc.code, cozeErr.Code)
				require.Equal(t, "fixture-request-id", cozeErr.LogID)
				if tc.message != "" {
					require.Equal(t, tc.message, cozeErr.Message)
				}
			case "auth":
				require.Error(t, err)
				authErr, ok := AsAuthError(err)
				require.True(t, ok)
				require.Equal(t, tc.status, authErr.HttpCode)
				require.Equal(t, tc.authCode, authErr.Code)
				require.Equal(t, tc.message, authErr.ErrorMessage)
				require.Equal(t, "fixture-request-id", authErr.LogID)
			case "generic":
				require.Error(t, err)
				_, ok := AsCozeError(err)
				require.False(t, ok)
				if tc.message != "" {
					require.Contains(t, err.Error(), tc.message)
				}
			}
			if tc.statusText {
				require.Contains(t, err.Error(), http.StatusText(tc.status))
			}
			require.Equal(t, len(tc.body), body.bytesRead)
			require.Equal(t, 1, body.closeCalls)
		})
	}
}

func TestHTTPStatusFailedNonJSONBodiesAreClosed(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		contentType string
		data        string
		headers     http.Header
	}{
		{name: "html", status: http.StatusBadGateway, contentType: "text/html", data: "<html>fixture gateway error</html>"},
		{name: "empty_file", status: http.StatusServiceUnavailable, contentType: "application/octet-stream"},
		{name: "json_attachment", status: http.StatusBadRequest, contentType: "application/json", data: `{"code":0}`, headers: http.Header{"Content-Disposition": {`attachment; filename="error.json"`}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &httpStatusTestBody{reader: strings.NewReader(tc.data)}
			client := httpStatusTestClient(tc.status, tc.contentType, body, tc.headers)
			_, err := client.Users.Me(context.Background())
			require.Error(t, err)
			require.Contains(t, err.Error(), http.StatusText(tc.status))
			_, ok := AsCozeError(err)
			require.False(t, ok)
			require.Zero(t, body.bytesRead)
			require.Equal(t, 1, body.closeCalls)
		})
	}
}

func TestHTTPStatusFailedSSEBodyIsClosed(t *testing.T) {
	body := &httpStatusTestBody{reader: strings.NewReader("event: error\ndata: fixture error\n\n")}
	client := httpStatusTestClient(http.StatusServiceUnavailable, "text/event-stream", body, nil)
	_, err := client.Chat.Stream(context.Background(), &CreateChatsReq{BotID: "fixture-bot", UserID: "fixture-user"})
	require.Error(t, err)
	cozeErr, ok := AsCozeError(err)
	require.True(t, ok)
	require.Equal(t, http.StatusServiceUnavailable, cozeErr.Code)
	require.Equal(t, "fixture-request-id", cozeErr.LogID)
	require.Zero(t, body.bytesRead)
	require.Equal(t, 1, body.closeCalls)
}

func TestHTTPStatusFallbackWithoutReasonPhrase(t *testing.T) {
	body := &httpStatusTestBody{reader: strings.NewReader(`{"msg":"fixture service error"}`)}
	client := NewCozeAPI(NewTokenAuth("fixture-token"), WithBaseURL("https://example.invalid"),
		WithHttpClient(newHTTPClientWithTransport(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Header:     http.Header{"Content-Type": {"application/json"}, httpLogIDKey: {"fixture-request-id"}},
				Body:       body,
				Request:    req,
			}, nil
		})))
	_, err := client.Users.Me(context.Background())
	require.Error(t, err)
	cozeErr, ok := AsCozeError(err)
	require.True(t, ok)
	require.Equal(t, http.StatusServiceUnavailable, cozeErr.Code)
	require.Contains(t, cozeErr.Message, "503 Service Unavailable")
	require.Contains(t, cozeErr.Message, "fixture service error")
	require.Equal(t, "fixture-request-id", cozeErr.LogID)
	require.Equal(t, 1, body.closeCalls)
}

func TestHTTPStatusJSONReadErrorIsPreserved(t *testing.T) {
	readErr := errors.New("fixture body read error")
	body := &httpStatusTestBody{readError: readErr}
	client := httpStatusTestClient(http.StatusBadGateway, "application/json", body, nil)
	_, err := client.Users.Me(context.Background())
	require.ErrorIs(t, err, readErr)
	require.Equal(t, 1, body.closeCalls)
}

func TestHTTPStatusSuccessfulFileBodyRemainsCallerOwned(t *testing.T) {
	const payload = "fixture file content"
	body := &httpStatusTestBody{reader: strings.NewReader(payload)}
	client := httpStatusTestClient(http.StatusOK, "audio/mpeg", body, nil)
	response, err := client.Audio.Speech.Create(context.Background(), &CreateAudioSpeechReq{Input: "fixture", VoiceID: "fixture-voice"})
	require.NoError(t, err)
	require.Same(t, body, response.Data)
	require.Zero(t, body.bytesRead)
	require.Zero(t, body.closeCalls)
	data, err := io.ReadAll(response.Data)
	require.NoError(t, err)
	require.Equal(t, payload, string(data))
	require.NoError(t, response.Data.Close())
	require.Equal(t, 1, body.closeCalls)
}

func TestHTTPStatusSuccessfulSSEBodyRemainsCallerOwned(t *testing.T) {
	body := &httpStatusTestBody{reader: strings.NewReader("event: done\ndata: [DONE]\n\n")}
	client := httpStatusTestClient(http.StatusOK, "text/event-stream", body, nil)
	stream, err := client.Chat.Stream(context.Background(), &CreateChatsReq{BotID: "fixture-bot", UserID: "fixture-user"})
	require.NoError(t, err)
	require.Zero(t, body.bytesRead)
	require.Zero(t, body.closeCalls)
	event, err := stream.Recv()
	require.NoError(t, err)
	require.Equal(t, ChatEventDone, event.Event)
	require.Zero(t, body.closeCalls)
	require.NoError(t, stream.Close())
	require.Equal(t, 1, body.closeCalls)
}

func TestHTTPStatusFailureIsVisibleToCallerRetry(t *testing.T) {
	responses := []struct {
		status int
		body   *httpStatusTestBody
	}{
		{http.StatusTooManyRequests, &httpStatusTestBody{reader: strings.NewReader(`{"message":"fixture rate limit"}`)}},
		{http.StatusOK, &httpStatusTestBody{reader: strings.NewReader(`{"code":0,"data":{"user_id":"fixture-user"}}`)}},
	}
	requests := 0
	client := NewCozeAPI(NewTokenAuth("fixture-token"), WithBaseURL("https://example.invalid"),
		WithHttpClient(newHTTPClientWithTransport(func(req *http.Request) (*http.Response, error) {
			response := responses[requests]
			requests++
			return &http.Response{
				StatusCode: response.status,
				Status:     fmt.Sprintf("%d %s", response.status, http.StatusText(response.status)),
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       response.body,
				Request:    req,
			}, nil
		})))
	var user *User
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		user, err = client.Users.Me(context.Background())
		if err == nil {
			break
		}
		cozeErr, ok := AsCozeError(err)
		require.True(t, ok)
		require.Equal(t, http.StatusTooManyRequests, cozeErr.Code)
	}
	require.NoError(t, err)
	require.Equal(t, 2, requests)
	require.Equal(t, "fixture-user", user.UserID)
	for _, response := range responses {
		require.Equal(t, 1, response.body.closeCalls)
	}
}
