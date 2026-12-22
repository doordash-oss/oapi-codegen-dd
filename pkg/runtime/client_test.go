// Copyright 2025 DoorDash, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific language governing permissions and limitations under the License.

package runtime

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockRequestOptions struct {
	pathParams map[string]any
	query      map[string]any
	body       any
	header     map[string]string
}

func (m mockRequestOptions) GetPathParams() (map[string]any, error) { return m.pathParams, nil }
func (m mockRequestOptions) GetQuery() (map[string]any, error)      { return m.query, nil }
func (m mockRequestOptions) GetBody() any                           { return m.body }
func (m mockRequestOptions) GetHeader() (map[string]string, error)  { return m.header, nil }

type MockHttpRequestDoer struct {
	response *http.Response
	err      error
}

func (m *MockHttpRequestDoer) Do(_ context.Context, _ *http.Request) (*http.Response, error) {
	return m.response, m.err
}

type MockPlainHTTPClient struct {
	response *http.Response
	err      error
}

func (m *MockPlainHTTPClient) Do(_ *http.Request) (*http.Response, error) {
	return m.response, m.err
}

func ptr[T any](v T) *T {
	return &v
}

// closeTrackingBody records how many times the response body was closed.
type closeTrackingBody struct {
	io.Reader
	closes int
}

func (b *closeTrackingBody) Close() error {
	b.closes++
	return nil
}

func TestClient_GetBaseURL(t *testing.T) {
	client := &Client{baseURL: "https://foo.bar"}
	assert.Equal(t, "https://foo.bar", client.GetBaseURL())
}

func TestClient_CreateRequest(t *testing.T) {
	tests := []struct {
		name                string
		params              RequestOptionsParameters
		expectedMethod      string
		expectedURL         string
		expectedError       bool
		expectedContentType string
	}{
		{
			name: "creates GET request successfully",
			params: RequestOptionsParameters{
				Options: mockRequestOptions{
					pathParams: map[string]any{"id": "123"},
					query:      map[string]any{"filter": "active", "tags": []string{"a", "b"}},
				},
				RequestURL:  "https://api.example.com/users/{id}",
				Method:      "GET",
				ContentType: "application/json",
				QueryEncoding: map[string]QueryEncoding{
					"tags": {Style: "deepObject", Explode: ptr(true)},
				},
			},
			expectedMethod:      "GET",
			expectedURL:         "https://api.example.com/users/123?filter=active&tags%5B%5D=a&tags%5B%5D=b",
			expectedError:       false,
			expectedContentType: "application/json",
		},
		{
			name: "creates POST request with body",
			params: RequestOptionsParameters{
				Options: mockRequestOptions{
					body:  map[string]string{"name": "test"},
					query: map[string]any{"foo": "bar", "tags": []string{"a", "b"}},
				},
				RequestURL:  "https://api.example.com/users",
				Method:      "POST",
				ContentType: "application/json",
			},
			expectedMethod:      "POST",
			expectedURL:         "https://api.example.com/users?foo=bar&tags=a&tags=b",
			expectedError:       false,
			expectedContentType: "application/json",
		},
		{
			name: "creates POST request without body",
			params: RequestOptionsParameters{
				Options:     mockRequestOptions{},
				RequestURL:  "https://api.example.com/users",
				Method:      "POST",
				ContentType: "application/json",
			},
			expectedMethod:      "POST",
			expectedURL:         "https://api.example.com/users",
			expectedError:       false,
			expectedContentType: "application/json",
		},
		{
			name: "creates POST request with body and sets Content-Type header from body encoding",
			params: RequestOptionsParameters{
				Options: mockRequestOptions{
					body: map[string]string{"name": "test"},
				},
				RequestURL: "https://api.example.com/users",
				Method:     "POST",
				BodyEncoding: map[string]FieldEncoding{
					"name": {Style: "form"},
				},
			},
			expectedMethod:      "POST",
			expectedURL:         "https://api.example.com/users",
			expectedError:       false,
			expectedContentType: "application/x-www-form-urlencoded",
		},
		{
			name: "creates POST request with body and uses header Content-Type",
			params: RequestOptionsParameters{
				Options: mockRequestOptions{
					body:   map[string]string{"name": "test"},
					header: map[string]string{"Content-Type": "application/x-www-form-urlencoded+foo"},
				},
				RequestURL: "https://api.example.com/users",
				Method:     "POST",
			},
			expectedMethod:      "POST",
			expectedURL:         "https://api.example.com/users",
			expectedError:       false,
			expectedContentType: "application/x-www-form-urlencoded+foo",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &Client{}
			req, err := client.CreateRequest(context.Background(), tt.params)

			if tt.expectedError {
				assert.Error(t, err)
				return
			}

			assert.NoError(t, err)
			assert.Equal(t, tt.expectedMethod, req.Method)
			assert.Equal(t, tt.expectedURL, req.URL.String())
			assert.Equal(t, tt.expectedContentType, req.Header.Get("Content-Type"))
		})
	}
}

func TestClientContentTypeHeaderControlsEncoding(t *testing.T) {
	const form = "application/x-www-form-urlencoded; charset=utf-8"
	for _, tt := range []struct {
		name    string
		headers map[string]string
	}{
		{"lowercase", map[string]string{"content-type": form}},
		{"mixed case", map[string]string{"CoNtEnT-TyPe": form}},
		{"canonical spelling takes precedence", map[string]string{"Content-Type": form, "content-type": "application/json"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := &Client{}
			req, err := client.CreateRequest(t.Context(), RequestOptionsParameters{
				RequestURL:  "https://example.com/users",
				Method:      http.MethodPost,
				ContentType: "application/json",
				Options: mockRequestOptions{
					header: tt.headers,
					body:   map[string]string{"name": "A & B"},
				},
			})
			require.NoError(t, err)
			body, err := io.ReadAll(req.Body)
			require.NoError(t, req.Body.Close())
			require.NoError(t, err)
			assert.Equal(t, []string{form}, req.Header.Values("Content-Type"))
			assert.Equal(t, "name=A+%26+B", string(body))
		})
	}
}

func TestClient_CreateRequest_no_options_passed(t *testing.T) {
	params := RequestOptionsParameters{
		RequestURL:  "https://api.example.com/users",
		Method:      "POST",
		ContentType: "application/json",
	}
	client := &Client{}

	req, err := client.CreateRequest(context.Background(), params)
	require.NoError(t, err)

	assert.Equal(t, "POST", req.Method)
	assert.Equal(t, "https://api.example.com/users", req.URL.String())
	assert.Equal(t, "application/json", req.Header.Get("Content-Type"))
}

func TestClient_ExecuteRequest(t *testing.T) {
	tests := []struct {
		name           string
		mockResponse   *http.Response
		mockError      error
		expectedError  bool
		expectedStatus int
	}{
		{
			name: "successful request",
			mockResponse: &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"status":"ok"}`)),
			},
			expectedStatus: http.StatusOK,
			expectedError:  false,
		},
		{
			name:          "failed request",
			mockError:     fmt.Errorf("network error"),
			expectedError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockDoer := &MockHttpRequestDoer{
				response: tt.mockResponse,
				err:      tt.mockError,
			}

			client := &Client{
				httpClient: mockDoer,
			}

			req, _ := http.NewRequest(http.MethodGet, "http://example.com", nil)
			resp, err := client.ExecuteRequest(context.Background(), req, "/test/{id}")

			if tt.expectedError {
				assert.Error(t, err)
				return
			}

			assert.NoError(t, err)
			assert.Equal(t, tt.expectedStatus, resp.StatusCode)
		})
	}
}

func TestClient_CreateRequest_streaming(t *testing.T) {
	tests := []struct {
		name           string
		options        RequestOptions
		stream         string
		expectedAccept string
		expectedMarked bool
	}{
		{
			name:           "marks the request and advertises the media type",
			stream:         "text/event-stream",
			expectedAccept: "text/event-stream",
			expectedMarked: true,
		},
		{
			name:           "leaves a caller-supplied Accept alone",
			options:        mockRequestOptions{header: map[string]string{"Accept": "application/json"}},
			stream:         "text/event-stream",
			expectedAccept: "application/json",
			expectedMarked: true,
		},
		{
			name:           "a non-streaming operation is untouched",
			expectedAccept: "",
			expectedMarked: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &Client{baseURL: "https://foo.bar"}
			req, err := client.CreateRequest(context.Background(), RequestOptionsParameters{
				Options:    tt.options,
				RequestURL: "https://foo.bar/events",
				Method:     http.MethodGet,
				Stream:     tt.stream,
			})
			require.NoError(t, err)

			assert.Equal(t, tt.expectedAccept, req.Header.Get("Accept"))
			assert.Equal(t, tt.expectedMarked, IsStreamingResponse(req.Context()))
		})
	}
}

func TestClient_ExecuteRequest_streaming(t *testing.T) {
	tests := []struct {
		name              string
		stream            string
		callCtxOnly       bool
		responseStatus    int
		responseType      string
		expectedStreaming bool
	}{
		{
			name:              "a sequential success is handed back unread",
			stream:            "text/event-stream",
			responseStatus:    http.StatusOK,
			responseType:      "text/event-stream",
			expectedStreaming: true,
		},
		{
			name:              "any 2xx counts, not just the documented one",
			stream:            "text/event-stream",
			responseStatus:    http.StatusAccepted,
			responseType:      "text/event-stream; charset=utf-8",
			expectedStreaming: true,
		},
		{
			name:              "a marker on the call context alone is honoured",
			callCtxOnly:       true,
			responseStatus:    http.StatusOK,
			responseType:      "application/x-ndjson",
			expectedStreaming: true,
		},
		{
			name:              "a non-sequential response is buffered",
			stream:            "text/event-stream",
			responseStatus:    http.StatusOK,
			responseType:      "application/json",
			expectedStreaming: false,
		},
		{
			name:              "an error response is buffered",
			stream:            "text/event-stream",
			responseStatus:    http.StatusInternalServerError,
			responseType:      "text/event-stream",
			expectedStreaming: false,
		},
		{
			name:              "an unmarked request is always buffered",
			responseStatus:    http.StatusOK,
			responseType:      "text/event-stream",
			expectedStreaming: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := &closeTrackingBody{Reader: strings.NewReader(`{"status":"ok"}`)}
			client := &Client{
				baseURL: "https://foo.bar",
				httpClient: &MockHttpRequestDoer{response: &http.Response{
					StatusCode: tt.responseStatus,
					Header:     http.Header{"Content-Type": []string{tt.responseType}},
					Body:       body,
				}},
			}

			ctx := context.Background()
			req, err := client.CreateRequest(ctx, RequestOptionsParameters{
				RequestURL: "https://foo.bar/events",
				Method:     http.MethodGet,
				Stream:     tt.stream,
			})
			require.NoError(t, err)
			if tt.callCtxOnly {
				ctx = WithStreamingResponse(ctx)
			}

			resp, err := client.ExecuteRequest(ctx, req, "/events")
			require.NoError(t, err)

			assert.Equal(t, tt.expectedStreaming, resp.Streaming)
			if tt.expectedStreaming {
				// The consumer owns the body, so it must still be open.
				assert.Nil(t, resp.Content)
				assert.Equal(t, 0, body.closes)
				assert.Same(t, body, resp.Raw.Body)
				return
			}
			assert.Equal(t, `{"status":"ok"}`, string(resp.Content))
			assert.Equal(t, 1, body.closes)
		})
	}
}

func TestIsStreamingResponse(t *testing.T) {
	// A nil context is a caller bug, but an exported helper should not panic.
	var missingCtx context.Context
	assert.False(t, IsStreamingResponse(missingCtx))
	assert.False(t, IsStreamingResponse(context.Background()))
	assert.True(t, IsStreamingResponse(WithStreamingResponse(context.Background())))
	assert.False(t, wantsStreamingResponse(context.Background(), nil))
}

func TestNewAPIClient(t *testing.T) {
	mockDoer := &MockHttpRequestDoer{}
	defaultDoer := httpClientDoer{client: http.DefaultClient}

	tests := []struct {
		name         string
		baseURL      string
		opts         []APIClientOption
		expectedDoer HttpRequestDoer
		expectError  bool
	}{
		{
			name:         "creates client with valid base URL",
			baseURL:      "https://api.example.com",
			expectedDoer: defaultDoer,
			expectError:  false,
		},
		{
			name:         "creates client with multiple options",
			baseURL:      "https://api.example.com",
			opts:         []APIClientOption{WithHTTPClient(mockDoer)},
			expectedDoer: mockDoer,
			expectError:  false,
		},
		{
			name:         "falls back to the default doer when given nil",
			baseURL:      "https://api.example.com",
			opts:         []APIClientOption{WithHTTPClient(nil)},
			expectedDoer: defaultDoer,
			expectError:  false,
		},
		{
			name:        "returns an option error",
			baseURL:     "https://api.example.com",
			opts:        []APIClientOption{func(*Client) error { return fmt.Errorf("bad option") }},
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewAPIClient(tt.baseURL, tt.opts...)
			if tt.expectError {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, strings.TrimSuffix(tt.baseURL, "/"), client.baseURL)
			assert.Equal(t, tt.expectedDoer, client.httpClient)
		})
	}
}

func TestNewAPIClient_default_doer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()

	// Editors can only swap the request context in place, so the doer must send req as is.
	var traced atomic.Bool
	editor := func(_ context.Context, req *http.Request) error {
		trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { traced.Store(true) }}
		*req = *req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
		return nil
	}

	client, err := NewAPIClient(srv.URL, WithRequestEditorFn(editor))
	require.NoError(t, err)

	ctx := context.Background()
	req, err := client.CreateRequest(ctx, RequestOptionsParameters{
		RequestURL: client.GetBaseURL() + "/status",
		Method:     http.MethodGet,
	})
	require.NoError(t, err)

	resp, err := client.ExecuteRequest(ctx, req, "/status")
	require.NoError(t, err)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, `{"status":"ok"}`, string(resp.Content))
	assert.True(t, traced.Load())
}

func TestWithBaseURL(t *testing.T) {
	tests := []struct {
		name     string
		baseURL  string
		opts     []APIClientOption
		expected string
	}{
		{
			name:     "overrides the constructor argument",
			baseURL:  "https://api.example.com",
			opts:     []APIClientOption{WithBaseURL("https://staging.example.com/")},
			expected: "https://staging.example.com",
		},
		{
			name:     "the last one wins",
			baseURL:  "https://api.example.com",
			opts:     []APIClientOption{WithBaseURL("https://staging.example.com"), WithBaseURL("https://dev.example.com")},
			expected: "https://dev.example.com",
		},
		{
			name:     "sets the base URL when the constructor argument is empty",
			opts:     []APIClientOption{WithBaseURL("https://api.example.com")},
			expected: "https://api.example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewAPIClient(tt.baseURL, tt.opts...)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, client.GetBaseURL())
		})
	}
}

func TestWithHTTPClient(t *testing.T) {
	mockDoer := &MockHttpRequestDoer{}
	client := &Client{}

	err := WithHTTPClient(mockDoer)(client)
	assert.NoError(t, err)
	assert.Equal(t, mockDoer, client.httpClient)
}

func TestWithStdHTTPClient(t *testing.T) {
	custom := &http.Client{}
	plain := &MockPlainHTTPClient{}

	tests := []struct {
		name           string
		client         HTTPClient
		expectedClient HTTPClient
	}{
		{
			name:           "sends requests with the given *http.Client",
			client:         custom,
			expectedClient: custom,
		},
		{
			name:           "sends requests with a plain Do-only client",
			client:         plain,
			expectedClient: plain,
		},
		{
			name:           "falls back to the default client when given a nil interface",
			expectedClient: http.DefaultClient,
		},
		{
			name:           "falls back to the default client when given a nil *http.Client",
			client:         (*http.Client)(nil),
			expectedClient: http.DefaultClient,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewAPIClient("https://api.example.com", WithStdHTTPClient(tt.client))
			require.NoError(t, err)

			doer, ok := client.httpClient.(httpClientDoer)
			require.True(t, ok)
			assert.Same(t, tt.expectedClient, doer.client)
		})
	}
}

func TestWithRequestEditorFn(t *testing.T) {
	editor := func(ctx context.Context, req *http.Request) error { return nil }
	client := &Client{}

	err := WithRequestEditorFn(editor)(client)
	assert.NoError(t, err)
	assert.Len(t, client.requestEditors, 1)
}

func TestReplacePathPlaceholders(t *testing.T) {
	tests := []struct {
		name           string
		url            string
		pathParams     map[string]any
		expectedResult string
	}{
		{
			name:           "replaces no placeholder",
			url:            "/users",
			pathParams:     map[string]any{"id": "123"},
			expectedResult: "/users",
		},
		{
			name:           "replaces single placeholder",
			url:            "/users/{id}",
			pathParams:     map[string]any{"id": "123"},
			expectedResult: "/users/123",
		},
		{
			name:           "replaces multiple placeholders",
			url:            "/users/{id}/posts/{postId}",
			pathParams:     map[string]any{"id": "123", "postId": "456"},
			expectedResult: "/users/123/posts/456",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := replacePathPlaceholders(tt.url, tt.pathParams)
			assert.Equal(t, tt.expectedResult, result)
		})
	}
}

func TestClientNumericPathParams(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.RequestURI)
	}))
	defer server.Close()

	client, err := NewAPIClient(server.URL)
	require.NoError(t, err)

	for _, tt := range []struct {
		amount any
		path   string
	}{
		{float64(1e6), "/prices/1000000"},
		{float64(1e-5), "/prices/0.00001"},
		{float32(-1e-5), "/prices/-0.00001"},
		{42.5, "/prices/42.5"},
		{42, "/prices/42"},
		{"1e6", "/prices/1e6"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			req, err := client.CreateRequest(t.Context(), RequestOptionsParameters{
				Method:     http.MethodGet,
				RequestURL: server.URL + "/prices/{amount}",
				Options:    mockRequestOptions{pathParams: map[string]any{"amount": tt.amount}},
			})
			require.NoError(t, err)
			resp, err := client.ExecuteRequest(t.Context(), req, "/prices/{amount}")
			require.NoError(t, err)
			assert.Equal(t, tt.path, string(resp.Content))
		})
	}
}

func TestClientBinaryUpload(t *testing.T) {
	for _, payload := range [][]byte{{0, 0xff, 'a', 'b', 'c'}, {}} {
		t.Run(fmt.Sprintf("bytes=%d", len(payload)), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.Equal(t, payload, body)
				assert.Equal(t, "application/octet-stream", r.Header.Get("Content-Type"))
				assert.Equal(t, int64(len(payload)), r.ContentLength)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			var file File
			file.InitFromBytes(payload, "chunk")
			client, err := NewAPIClient(server.URL)
			require.NoError(t, err)
			req, err := client.CreateRequest(context.Background(), RequestOptionsParameters{
				RequestURL: server.URL, Method: http.MethodPatch, ContentType: "application/octet-stream",
				Options: mockRequestOptions{body: &file},
			})
			require.NoError(t, err)
			require.NotNil(t, req.GetBody)
			replay, err := req.GetBody()
			require.NoError(t, err)
			got, err := io.ReadAll(replay)
			require.NoError(t, err)
			require.NoError(t, replay.Close())
			assert.Equal(t, payload, got)
			resp, err := server.Client().Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		})
	}
}

func TestClientJSONFileKeepsJSONEncoding(t *testing.T) {
	for _, contentType := range []string{
		"application/json",
		"Application/JSON; charset=utf-8",
		"application/problem+json; charset=utf-8",
		"application/json; invalid-parameter",
	} {
		t.Run(contentType, func(t *testing.T) {
			var file File
			file.InitFromBytes([]byte("abc"), "chunk")
			client, err := NewAPIClient("http://example.com")
			require.NoError(t, err)
			req, err := client.CreateRequest(context.Background(), RequestOptionsParameters{
				RequestURL: "http://example.com", Method: http.MethodPost, ContentType: contentType,
				Options: mockRequestOptions{body: &file},
			})
			require.NoError(t, err)
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.NoError(t, req.Body.Close())
			assert.Equal(t, `"YWJj"`, string(body))
		})
	}
}
