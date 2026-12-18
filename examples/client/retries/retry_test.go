package retries

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newClient builds a generated client whose HTTP client retries.
func newClient(t *testing.T, srv *httptest.Server) *Client {
	t.Helper()
	httpClient := &http.Client{Transport: retryTransport{
		next:       srv.Client().Transport,
		maxRetries: 3,
		baseDelay:  time.Millisecond,
		maxDelay:   50 * time.Millisecond,
	}}
	client, err := NewDefaultClient(srv.URL, runtime.WithStdHTTPClient(httpClient))
	require.NoError(t, err)
	return client
}

// flaky answers with status for the first failures requests, then with an item.
func flaky(failures int32, status int, hits *atomic.Int32, header http.Header) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) <= failures {
			for k, v := range header {
				w.Header()[k] = v
			}
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = w.Write([]byte(`{"name":"ok"}`))
	})
}

func getItem(client *Client) (*GetItemResponse, error) {
	return client.GetItem(context.Background(), &GetItemRequestOptions{PathParams: &GetItemPath{ID: "1"}})
}

func TestRetriesIdempotentRequest(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(flaky(2, http.StatusServiceUnavailable, &hits, nil))
	defer srv.Close()

	got, err := getItem(newClient(t, srv))

	require.NoError(t, err)
	assert.Equal(t, "ok", *got.Name)
	assert.EqualValues(t, 3, hits.Load())
}

func TestGivesUpAfterMaxRetries(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(flaky(100, http.StatusBadGateway, &hits, nil))
	defer srv.Close()

	_, err := getItem(newClient(t, srv))

	require.Error(t, err)
	assert.EqualValues(t, 4, hits.Load(), "one attempt and three retries")
}

func TestDoesNotRetryOtherStatuses(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(flaky(100, http.StatusBadRequest, &hits, nil))
	defer srv.Close()

	_, err := getItem(newClient(t, srv))

	require.Error(t, err)
	assert.EqualValues(t, 1, hits.Load())
}

func TestRetriesTransportError(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			require.NoError(t, err)
			_ = conn.Close() // the client sees a reset connection
			return
		}
		_, _ = w.Write([]byte(`{"name":"ok"}`))
	}))
	defer srv.Close()

	got, err := getItem(newClient(t, srv))

	require.NoError(t, err)
	assert.Equal(t, "ok", *got.Name)
	assert.EqualValues(t, 2, hits.Load())
}

func TestPostIsNotRetriedWithoutKey(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(flaky(100, http.StatusServiceUnavailable, &hits, nil))
	defer srv.Close()
	client := newClient(t, srv)

	_, err := client.CreateItem(context.Background(), &CreateItemRequestOptions{Body: &CreateItemBody{Name: ptr("a")}})

	require.Error(t, err)
	assert.EqualValues(t, 1, hits.Load(), "a second POST could create a second item")
}

func TestPostWithIdempotencyKeyIsRetried(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(flaky(1, http.StatusServiceUnavailable, &hits, nil))
	defer srv.Close()
	client := newClient(t, srv)
	withKey := func(_ context.Context, req *http.Request) error {
		req.Header.Set("Idempotency-Key", "k-1")
		return nil
	}

	_, err := client.CreateItem(context.Background(), &CreateItemRequestOptions{Body: &CreateItemBody{Name: ptr("a")}}, withKey)

	require.NoError(t, err)
	assert.EqualValues(t, 2, hits.Load())
}

func TestBodyIsSentAgain(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		if len(bodies) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	client := newClient(t, srv)

	got, err := client.PutItem(context.Background(), &PutItemRequestOptions{
		PathParams: &PutItemPath{ID: "1"},
		Body:       &PutItemBody{Name: ptr("replayed")},
	})

	require.NoError(t, err)
	assert.Equal(t, "replayed", *got.Name)
	require.Len(t, bodies, 2)
	assert.JSONEq(t, bodies[0], bodies[1])
}

func TestBodyThatCannotBeRecreatedIsNotRetried(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(flaky(100, http.StatusServiceUnavailable, &hits, nil))
	defer srv.Close()
	transport := retryTransport{next: srv.Client().Transport, maxRetries: 3, baseDelay: time.Millisecond, maxDelay: time.Millisecond}
	req, err := http.NewRequest(http.MethodPut, srv.URL, io.NopCloser(strings.NewReader("x")))
	require.NoError(t, err)
	require.Nil(t, req.GetBody)

	resp, err := transport.RoundTrip(req)

	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.EqualValues(t, 1, hits.Load())
}

func TestRetryAfter(t *testing.T) {
	t.Run("zero seconds retries at once", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(flaky(1, http.StatusTooManyRequests, &hits, http.Header{"Retry-After": {"0"}}))
		defer srv.Close()

		_, err := getItem(newClient(t, srv))

		require.NoError(t, err)
		assert.EqualValues(t, 2, hits.Load())
	})

	t.Run("a date in the past retries at once", func(t *testing.T) {
		var hits atomic.Int32
		past := time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)
		srv := httptest.NewServer(flaky(1, http.StatusTooManyRequests, &hits, http.Header{"Retry-After": {past}}))
		defer srv.Close()

		_, err := getItem(newClient(t, srv))

		require.NoError(t, err)
		assert.EqualValues(t, 2, hits.Load())
	})

	t.Run("a wait longer than the cap is not waited out", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(flaky(100, http.StatusTooManyRequests, &hits, http.Header{"Retry-After": {"3600"}}))
		defer srv.Close()

		_, err := getItem(newClient(t, srv))

		require.Error(t, err)
		assert.EqualValues(t, 1, hits.Load())
	})

	t.Run("garbage is ignored in favour of backoff", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(flaky(1, http.StatusTooManyRequests, &hits, http.Header{"Retry-After": {"soon"}}))
		defer srv.Close()

		_, err := getItem(newClient(t, srv))

		require.NoError(t, err)
		assert.EqualValues(t, 2, hits.Load())
	})
}

func TestStopsWhenContextEnds(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(flaky(100, http.StatusServiceUnavailable, &hits, nil))
	defer srv.Close()
	client := newClient(t, srv)
	client.apiClient = mustAPIClient(t, srv, retryTransport{
		next: srv.Client().Transport, maxRetries: 10, baseDelay: time.Hour, maxDelay: time.Hour,
	})

	t.Run("a deadline shorter than the wait returns the response", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		_, err := client.GetItem(ctx, &GetItemRequestOptions{PathParams: &GetItemPath{ID: "1"}})

		require.Error(t, err)
		assert.EqualValues(t, 1, hits.Load(), "waiting an hour would outlive the deadline")
	})

	t.Run("cancelling during the wait returns at once", func(t *testing.T) {
		hits.Store(0)
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			for hits.Load() == 0 {
				time.Sleep(time.Millisecond)
			}
			cancel()
		}()
		start := time.Now()

		_, err := client.GetItem(ctx, &GetItemRequestOptions{PathParams: &GetItemPath{ID: "1"}})

		require.Error(t, err)
		assert.Less(t, time.Since(start), 5*time.Second)
	})
}

func TestDecodesTheLastAttempt(t *testing.T) {
	// The earlier attempt's HTML error page must not reach the JSON decoder.
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("<html>bad gateway</html>"))
			return
		}
		_ = json.NewEncoder(w).Encode(Item{Name: ptr("second")})
	}))
	defer srv.Close()

	got, err := getItem(newClient(t, srv))

	require.NoError(t, err)
	assert.Equal(t, "second", *got.Name)
}

func ptr[T any](v T) *T { return &v }

func mustAPIClient(t *testing.T, srv *httptest.Server, transport http.RoundTripper) runtime.APIClient {
	t.Helper()
	apiClient, err := runtime.NewAPIClient(srv.URL, runtime.WithStdHTTPClient(&http.Client{Transport: transport}))
	require.NoError(t, err)
	return apiClient
}
