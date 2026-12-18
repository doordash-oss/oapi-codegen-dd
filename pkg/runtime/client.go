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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

type RequestOptions interface {
	GetPathParams() (map[string]any, error)
	GetQuery() (map[string]any, error)
	GetBody() any
	GetHeader() (map[string]string, error)
}

// RequestOptionsParameters holds the parameters for creating a request.
type RequestOptionsParameters struct {
	Options       RequestOptions
	RequestURL    string
	Method        string
	ContentType   string
	BodyEncoding  map[string]FieldEncoding
	QueryEncoding map[string]QueryEncoding

	// Stream is the sequential response media type this operation expects,
	// e.g. "text/event-stream". Non-empty marks the request so ExecuteRequest
	// leaves the body unread, and supplies Accept when the caller has not.
	Stream string
}

// RequestEditorFn is the function signature for the RequestEditor callback function
type RequestEditorFn func(ctx context.Context, req *http.Request) error

type HttpRequestDoer interface {
	Do(context context.Context, req *http.Request) (*http.Response, error)
}

type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// httpClientDoer adapts an HTTPClient to HttpRequestDoer.
type httpClientDoer struct {
	client HTTPClient
}

// Do sends req under its own context, which CreateRequest derives from ctx.
// Swapping ctx back in would drop whatever request editors attached to it.
func (d httpClientDoer) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	return d.client.Do(req)
}

type Response struct {
	Content    []byte
	StatusCode int
	Headers    http.Header
	Raw        *http.Response

	// Streaming is true when Content was left unread because the body frames a
	// sequence of items. Raw.Body is still open and the consumer must close it.
	Streaming bool
}

type APIClient interface {
	GetBaseURL() string
	CreateRequest(ctx context.Context, params RequestOptionsParameters, reqEditors ...RequestEditorFn) (*http.Request, error)
	ExecuteRequest(ctx context.Context, req *http.Request, operationPath string) (*Response, error)
}

// Client is a client for making API requests.
// BaseURL is the base URL for the API.
// httpClient is the HTTP client to use for making requests.
// requestEditors is a list of callbacks for modifying requests which are generated before sending over the network.
type Client struct {
	baseURL        string
	httpClient     HttpRequestDoer
	requestEditors []RequestEditorFn
}

// GetBaseURL returns the base URL of the API client.
func (c *Client) GetBaseURL() string {
	return c.baseURL
}

// CreateRequest creates a new HTTP request with the given parameters and applies any request editors.
// It returns the created request or an error if the request could not be created.
func (c *Client) CreateRequest(ctx context.Context, params RequestOptionsParameters, reqEditors ...RequestEditorFn) (*http.Request, error) {
	req, err := createRequest(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("error creating request: %w", err)
	}

	if err = c.applyEditors(ctx, req, reqEditors); err != nil {
		return nil, fmt.Errorf("error applying request editors: %w", err)
	}

	return req, nil
}

// ExecuteRequest sends the HTTP request and returns the response.
// It records the HTTP call with latency if an HTTPCallRecorder is set.
func (c *Client) ExecuteRequest(ctx context.Context, req *http.Request, operationPath string) (*Response, error) {
	resp, err := c.httpClient.Do(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("error sending request: %w", err)
	}

	if resp == nil {
		return nil, nil
	}

	// Return a sequential body unread. All three conditions matter: a server
	// that ignored Accept and replied with JSON is still buffered, and error
	// responses still reach the usual decode path.
	if wantsStreamingResponse(ctx, req) && resp.StatusCode/100 == 2 && IsSequentialMediaType(resp.Header.Get("Content-Type")) {
		return &Response{
			StatusCode: resp.StatusCode,
			Headers:    resp.Header,
			Raw:        resp,
			Streaming:  true,
		}, nil
	}

	var bodyBytes []byte
	if resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
		var err error
		bodyBytes, err = io.ReadAll(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("error reading response body: %w", err)
		}
	}

	return &Response{
		Content:    bodyBytes,
		StatusCode: resp.StatusCode,
		Headers:    resp.Header,
		Raw:        resp,
	}, nil
}

// applyEditors applies all the request editors to the request.
func (c *Client) applyEditors(ctx context.Context, req *http.Request, additionalEditors []RequestEditorFn) error {
	for _, r := range c.requestEditors {
		if err := r(ctx, req); err != nil {
			return err
		}
	}

	for _, r := range additionalEditors {
		if err := r(ctx, req); err != nil {
			return err
		}
	}
	return nil
}

// APIClientOption allows setting custom parameters during construction.
type APIClientOption func(*Client) error

// NewAPIClient creates a new client, with reasonable defaults.
func NewAPIClient(baseURL string, opts ...APIClientOption) (*Client, error) {
	res := &Client{
		baseURL: strings.TrimSuffix(baseURL, "/"),
	}

	// mutate client and add all optional params
	for _, opt := range opts {
		if err := opt(res); err != nil {
			return nil, err
		}
	}

	if res.httpClient == nil {
		res.httpClient = httpClientDoer{client: http.DefaultClient}
	}

	return res, nil
}

// WithBaseURL overrides the baseURL passed to NewAPIClient. Options apply in
// order, so the last WithBaseURL wins.
func WithBaseURL(baseURL string) APIClientOption {
	return func(c *Client) error {
		c.baseURL = strings.TrimSuffix(baseURL, "/")
		return nil
	}
}

// WithHTTPClient allows overriding the default Doer, which sends requests
// with http.DefaultClient. A nil doer falls back to the default. For a plain
// *http.Client, use WithStdHTTPClient.
func WithHTTPClient(doer HttpRequestDoer) APIClientOption {
	return func(c *Client) error {
		c.httpClient = doer
		return nil
	}
}

// WithStdHTTPClient sends requests with client. A nil client falls back to the default.
func WithStdHTTPClient(client HTTPClient) APIClientOption {
	// A nil *http.Client boxed into HTTPClient isn't itself a nil interface.
	if client == nil {
		return WithHTTPClient(nil)
	}
	if c, ok := client.(*http.Client); ok && c == nil {
		return WithHTTPClient(nil)
	}
	return WithHTTPClient(httpClientDoer{client: client})
}

// WithRequestEditorFn allows setting up a callback function, which will be
// called right before sending the request. This can be used to mutate the request.
func WithRequestEditorFn(fn RequestEditorFn) APIClientOption {
	return func(c *Client) error {
		c.requestEditors = append(c.requestEditors, fn)
		return nil
	}
}

// streamingResponseKey marks a request whose response body must be returned
// unread. Unexported so WithStreamingResponse is the only way to set it.
type streamingResponseKey struct{}

// WithStreamingResponse marks ctx so ExecuteRequest returns the response body
// unread instead of buffering it into Response.Content. A custom APIClient
// should honour it the same way.
func WithStreamingResponse(ctx context.Context) context.Context {
	return context.WithValue(ctx, streamingResponseKey{}, true)
}

// IsStreamingResponse reports whether ctx was marked by WithStreamingResponse.
func IsStreamingResponse(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	marked, _ := ctx.Value(streamingResponseKey{}).(bool)
	return marked
}

// wantsStreamingResponse checks both contexts, so the marker survives a custom
// client that swaps one of them.
func wantsStreamingResponse(ctx context.Context, req *http.Request) bool {
	if IsStreamingResponse(ctx) {
		return true
	}
	return req != nil && IsStreamingResponse(req.Context())
}

// createRequest creates a new POST request with the given URL, payload and headers.
func createRequest(ctx context.Context, params RequestOptionsParameters) (*http.Request, error) {
	options := params.Options

	var (
		err         error
		pathParams  map[string]any
		queryParams map[string]any
		headers     map[string]string
		payload     any
	)

	if options != nil {
		pathParams, err = options.GetPathParams()
		if err != nil {
			return nil, err
		}

		queryParams, err = options.GetQuery()
		if err != nil {
			return nil, err
		}

		headers, err = options.GetHeader()
		if err != nil {
			return nil, err
		}

		payload = options.GetBody()
	}

	reqURL := strings.TrimSuffix(params.RequestURL, "/")
	reqURL = replacePathPlaceholders(reqURL, pathParams)

	if len(queryParams) > 0 {
		queryValue, err := EncodeQueryFields(queryParams, params.QueryEncoding)
		if err != nil {
			return nil, fmt.Errorf("error encoding query params: %w", err)
		}
		reqURL = fmt.Sprintf("%s?%s", reqURL, queryValue)
	}

	var contentType string
	if params.ContentType != "" {
		contentType = params.ContentType
	}

	// if header exists, prefer that value as contentType for encoding decision
	if _, ok := headers["Content-Type"]; ok {
		contentType = headers["Content-Type"]
	}

	if contentType == "" {
		contentType = "application/json"
		if len(params.BodyEncoding) > 0 {
			contentType = "application/x-www-form-urlencoded"
		}
	}

	if headers == nil {
		headers = map[string]string{}
	}

	httpHeaders := http.Header{}
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		httpHeaders.Set(k, headers[k])
	}

	var (
		bodyBytes  []byte
		bodyReader io.Reader
	)

	// Encode payload according to decided contentType
	if payload != nil {
		ctLower := strings.ToLower(strings.TrimSpace(contentType))
		switch {
		case strings.HasPrefix(ctLower, "application/x-www-form-urlencoded"):
			encodedPayload, err := EncodeFormFields(payload, params.BodyEncoding)
			if err != nil {
				return nil, fmt.Errorf("error encoding form values: %w", err)
			}
			bodyBytes = []byte(encodedPayload)
		default:
			mediaType := baseMediaType(contentType)
			if mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") {
				bodyBytes, err = json.Marshal(payload)
			} else {
				// A binary schema generates File. Its JSON marshaler encodes
				// base64, which must not be used for a raw file body.
				switch file := payload.(type) {
				case File:
					bodyBytes, err = file.Bytes()
				case *File:
					if file != nil {
						bodyBytes, err = file.Bytes()
					}
				default:
					bodyBytes, err = json.Marshal(payload)
				}
			}
			if err != nil {
				return nil, err
			}
		}
	}

	if bodyBytes != nil {
		bodyReader = bytes.NewReader(bodyBytes)
	}

	req, err := http.NewRequestWithContext(ctx, params.Method, reqURL, bodyReader)
	if err != nil {
		return nil, err
	}

	httpHeaders.Set("Content-Type", contentType)
	req.Header = httpHeaders

	if params.Stream != "" {
		if req.Header.Get("Accept") == "" {
			req.Header.Set("Accept", params.Stream)
		}
		req = req.WithContext(WithStreamingResponse(req.Context()))
	}

	if bodyBytes != nil {
		req.ContentLength = int64(len(bodyBytes))
		req.Header.Set("Content-Length", strconv.Itoa(len(bodyBytes)))

		// NewRequest already wrapped the reader into a ReadCloser, but set GetBody
		// so transports can recreate a fresh reader when needed.
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bodyBytes)), nil
		}
	}

	return req, nil
}

func replacePathPlaceholders(reqURL string, pathParams map[string]any) string {
	for k, v := range pathParams {
		var value string
		switch v := v.(type) {
		case float32:
			value = strconv.FormatFloat(float64(v), 'f', -1, 32)
		case float64:
			value = strconv.FormatFloat(v, 'f', -1, 64)
		default:
			value = fmt.Sprintf("%v", v)
		}
		reqURL = strings.ReplaceAll(reqURL, fmt.Sprintf("{%s}", k), url.PathEscape(value))
	}
	return reqURL
}

var _ APIClient = (*Client)(nil)
