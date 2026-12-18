# Retries

The generated client does not retry. A connection reset, a `503` or a `429` comes back
to the caller as an error, exactly once.

This is deliberate. What counts as safe to retry differs between services: which methods
are idempotent in practice, which statuses are transient, how long a `Retry-After` may
be trusted, whether the request carries a signature that expires. A built-in default
would be wrong for some of them, and a wrong retry default can mean a duplicate
`POST /payments`. So the client gives you the place to plug a policy in, and this page
shows two ways to do it.

## Where retries plug in

Every generated client is built on `runtime.NewAPIClient`, and
`NewDefaultClient(baseURL, opts...)` passes its options straight through. Two of them
take over how requests are sent:

| Option | Takes |
|---|---|
| `runtime.WithStdHTTPClient(client)` | anything with `Do(*http.Request) (*http.Response, error)`, such as an `*http.Client` |
| `runtime.WithHTTPClient(doer)` | a `runtime.HttpRequestDoer`, which also receives the `context.Context` |

Retrying belongs in the transport you hand over, so every operation gets it and no
generated code changes.

The client also prepares requests so they can be sent again: every request with a body
has `req.GetBody` set, which returns a fresh reader over the same bytes.

## With a library

[`hashicorp/go-retryablehttp`](https://github.com/hashicorp/go-retryablehttp) handles
backoff, `Retry-After` and body replay. Its default policy retries every method, so
narrow it:

```go
func idempotentOnly(ctx context.Context, resp *http.Response, err error) (bool, error) {
	if resp != nil {
		switch resp.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete:
		default:
			return false, err
		}
	}
	return retryablehttp.DefaultRetryPolicy(ctx, resp, err)
}

retrying := retryablehttp.NewClient()
retrying.RetryMax = 3
retrying.RetryWaitMin = 200 * time.Millisecond
retrying.RetryWaitMax = 5 * time.Second
retrying.CheckRetry = idempotentOnly

client, err := NewDefaultClient(baseURL, runtime.WithStdHTTPClient(retrying.StandardClient()))
```

## With the standard library

When a dependency is not worth it, a single-file `RoundTripper` of about 140 lines does the
job. This one is tested in
[`examples/client/retries`](https://github.com/doordash-oss/oapi-codegen-dd/tree/main/examples/client/retries/){:target="_blank"}.
Copy it and change the two functions that carry the policy, `shouldRetry` and `delay`:

```go title="examples/client/retries/retry.go"
--8<-- "client/retries/retry.go"
```

Hand it to the client through an `*http.Client`:

```go
httpClient := &http.Client{Transport: retryTransport{
	next:       http.DefaultTransport,
	maxRetries: 3,
	baseDelay:  200 * time.Millisecond,
	maxDelay:   5 * time.Second,
}}

client, err := NewDefaultClient(baseURL, runtime.WithStdHTTPClient(httpClient))
```

## What to decide before copying

- **Idempotency.** Retry `GET`, `HEAD`, `OPTIONS`, `PUT` and `DELETE`. Retry `POST` and
  `PATCH` only when the server deduplicates, for example by an `Idempotency-Key`
  header. Retrying a request whose first attempt may have been processed is how
  duplicates happen.
- **Request editors run once.** `WithRequestEditorFn` and the per-call editors run when
  the request is built, not on every attempt. A retry sends the same signature,
  timestamp or token, so a short-lived credential can be stale by the second attempt.
  If yours is, refresh it inside the transport instead.
- **Timeouts.** A timeout on the `*http.Client` applies to each attempt. The deadline of
  the `context` you pass to an operation is the total. Set the second one, and make the
  transport give up when the next wait would pass it.
- **`Retry-After`.** Honor it, but cap it. A server that asks for an hour should get
  its response returned, not a goroutine parked.
- **Bodies.** Drain and close the response of a failed attempt, or the connection is
  not reused. Do not retry a request whose body cannot be recreated.
- **Streaming.** Retry only until the response headers arrive. Once a
  [stream](streaming.md) is returned to the caller, it is theirs.
