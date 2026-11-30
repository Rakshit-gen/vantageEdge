package proxy

import (
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/vantageedge/backend/internal/egress"
	"github.com/vantageedge/backend/internal/gateway/ingress"
	"github.com/vantageedge/backend/internal/models"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"golang.org/x/net/http/httpguts"
)

type ReverseProxy struct {
	client *http.Client
}

// NewReverseProxy builds a ReverseProxy with one shared client and
// transport (connection pooling across requests). maxTimeout is an
// absolute ceiling; per-request timeouts (from route/origin config) are
// applied via context and can only be shorter, never longer.
func NewReverseProxy(maxTimeout time.Duration) *ReverseProxy {
	return NewReverseProxyWithPolicy(maxTimeout, nil)
}

func NewReverseProxyWithPolicy(maxTimeout time.Duration, policy *egress.Policy) *ReverseProxy {
	if maxTimeout <= 0 {
		maxTimeout = 60 * time.Second
	}
	// The default transport keeps only 2 idle connections per host, which
	// throttles a gateway that funnels most traffic to a handful of
	// origins into constant connection churn (and ephemeral-port
	// exhaustion under load). Raise the pool and set explicit dial/handshake
	// timeouts so a slow origin can't tie a request up past its deadline.
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          200,
		MaxIdleConnsPerHost:   100,
		MaxConnsPerHost:       128,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	var upstreamTransport http.RoundTripper = transport
	if policy != nil {
		upstreamTransport = policy.Transport(transport)
	}
	return &ReverseProxy{
		client: &http.Client{
			Timeout:   maxTimeout,
			Transport: upstreamTransport,
			// A gateway forwards the origin's 3xx to the caller verbatim;
			// it must not chase Location itself (wrong body/status, and a
			// redirect to an internal address would be an SSRF vector).
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// ProxyRequest forwards a request to an origin and returns the response.
// If timeout is positive, it bounds this attempt via the request context
// (in addition to the client's own ceiling timeout).
//
// The returned cancel func must be called by the caller only after it has
// finished reading resp.Body (e.g. after WriteResponse), not deferred
// immediately here: canceling the context as soon as headers arrive would
// abort the in-flight body stream and truncate every response.
func (rp *ReverseProxy) ProxyRequest(
	ctx context.Context,
	req *http.Request,
	origin *models.Origin,
	pathRewrite *PathRewrite,
	timeout time.Duration,
) (*http.Response, context.CancelFunc, error) {
	cancel := func() {}
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}

	// Clone the request
	proxyReq := req.Clone(ctx)

	parsedURL, err := outboundURL(req, origin, pathRewrite)
	if err != nil {
		cancel()
		return nil, cancel, err
	}
	proxyReq.URL = parsedURL
	proxyReq.RequestURI = ""

	// Send the origin's host in the Host header, not the gateway's inbound
	// host. req.Clone copies the caller's Host (e.g. the tenant subdomain
	// or the gateway's own domain), and any origin that virtual-hosts —
	// most SaaS backends, httpbin, anything behind a shared proxy — 404s or
	// misroutes on an unrecognised Host. The caller's original host is
	// still forwarded as X-Forwarded-Host below.
	proxyReq.Host = parsedURL.Host

	// Remove hop-by-hop headers
	removeHopByHop(proxyReq.Header)

	ingress.SetForwarding(proxyReq.Header, req)

	// Propagate the gateway's trace context so an OTel-instrumented origin
	// continues the same distributed trace instead of starting a new one.
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(proxyReq.Header))

	// Send the request
	resp, err := rp.client.Do(proxyReq)
	if err != nil {
		cancel()
		return nil, cancel, err
	}

	return resp, cancel, nil
}

func outboundURL(req *http.Request, origin *models.Origin, pathRewrite *PathRewrite) (*url.URL, error) {
	parsedURL, err := url.Parse(origin.URL)
	if err != nil {
		return nil, err
	}
	requestPath := req.URL.EscapedPath()
	if pathRewrite != nil {
		requestPath = pathRewrite.Pattern.ReplaceAllString(requestPath, pathRewrite.Target)
		interpreted, err := url.PathUnescape(requestPath)
		candidate := &http.Request{URL: &url.URL{Path: interpreted, RawPath: requestPath}}
		if err != nil || candidate.URL.EscapedPath() != requestPath || !ingress.ValidatePath(candidate) {
			return nil, errors.New("path rewrite produced an invalid upstream path")
		}
	}
	basePath := strings.TrimRight(parsedURL.EscapedPath(), "/")
	escapedPath := basePath + "/" + strings.TrimPrefix(requestPath, "/")
	path, err := url.PathUnescape(escapedPath)
	if err != nil {
		return nil, err
	}
	parsedURL.Path = path
	parsedURL.RawPath = escapedPath
	if parsedURL.RawQuery != "" && req.URL.RawQuery != "" {
		parsedURL.RawQuery += "&"
	}
	parsedURL.RawQuery += req.URL.RawQuery
	parsedURL.ForceQuery = parsedURL.ForceQuery || req.URL.ForceQuery
	return parsedURL, nil
}

func IsWebSocket(req *http.Request) bool {
	return req.ProtoMajor == 1 && req.Method == http.MethodGet &&
		httpguts.HeaderValuesContainsToken(req.Header.Values("Connection"), "upgrade") &&
		strings.EqualFold(req.Header.Get("Upgrade"), "websocket")
}

func RequestsEventStream(req *http.Request) bool {
	if req.Method != http.MethodGet {
		return false
	}
	for _, value := range req.Header.Values("Accept") {
		for _, item := range strings.Split(value, ",") {
			mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(item))
			if err == nil && mediaType == "text/event-stream" {
				q, specified := params["q"]
				if !specified {
					return true
				}
				weight, err := strconv.ParseFloat(q, 64)
				if err == nil && weight > 0 && weight <= 1 {
					return true
				}
			}
		}
	}
	return false
}

// ServeStream uses the same egress and target policy as ordinary requests.
func (rp *ReverseProxy) ServeStream(w http.ResponseWriter, req *http.Request, origin *models.Origin, rewrite *PathRewrite) int {
	websocket := IsWebSocket(req)
	if !websocket {
		req = req.Clone(req.Context())
		req.Header.Del("Upgrade")
	}

	target, err := outboundURL(req, origin, rewrite)
	if err != nil {
		http.Error(w, "Invalid upstream target", http.StatusBadGateway)
		return http.StatusBadGateway
	}
	statusCode := http.StatusBadGateway
	proxy := httputil.ReverseProxy{
		Transport: rp.client.Transport,
		Rewrite: func(request *httputil.ProxyRequest) {
			request.Out.URL = target
			request.Out.Host = target.Host
			ingress.SetForwarding(request.Out.Header, request.In)
			otel.GetTextMapPropagator().Inject(request.In.Context(), propagation.HeaderCarrier(request.Out.Header))
		},
		ModifyResponse: func(resp *http.Response) error {
			if !websocket && resp.StatusCode == http.StatusOK {
				mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
				if mediaType != "text/event-stream" {
					return errors.New("origin did not return an event stream")
				}
			}
			statusCode = resp.StatusCode
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			statusCode = http.StatusBadGateway
			http.Error(w, "Bad gateway", statusCode)
		},
	}
	proxy.ServeHTTP(w, req)
	return statusCode
}

// SanitizedResponseHeaders copies response headers suitable for forwarding.
func SanitizedResponseHeaders(source http.Header) http.Header {
	header := source.Clone()
	removeHopByHop(header)
	return header
}

// WriteResponse writes a proxied response back to the client
func (rp *ReverseProxy) WriteResponse(w http.ResponseWriter, resp *http.Response) error {
	// Copy headers
	for key, values := range resp.Header {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}

	// Remove hop-by-hop headers
	removeHopByHop(w.Header())

	// Trailers are only populated after reading the body through EOF.
	for name := range resp.Trailer {
		if httpguts.ValidTrailerHeader(name) {
			w.Header().Add("Trailer", name)
		}
	}
	if len(resp.Trailer) > 0 {
		w.Header().Del("Content-Length")
	}
	w.WriteHeader(resp.StatusCode)
	defer resp.Body.Close()

	var err error
	if isStreaming(resp) {
		err = copyAndFlush(w, resp.Body)
	} else {
		_, err = io.Copy(w, resp.Body)
	}
	if err != nil {
		return err
	}
	if len(resp.Trailer) > 0 {
		// Prevent automatic Content-Length for small responses so trailers
		// discovered at EOF can also be written on HTTP/1.1.
		_ = http.NewResponseController(w).Flush()
		for name, values := range resp.Trailer {
			if httpguts.ValidTrailerHeader(name) {
				w.Header()[http.TrailerPrefix+name] = values
			}
		}
	}
	return nil
}

// isStreaming reports whether a response should be flushed to the client
// incrementally rather than copied in one shot.
func isStreaming(resp *http.Response) bool {
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return true
	}
	// ContentLength -1 means the origin did not declare a length (chunked
	// or streamed); a known length is a bounded body that io.Copy handles.
	return resp.ContentLength < 0
}

// copyAndFlush streams src to w, flushing after every chunk so the caller
// sees data without waiting for the whole body.
func copyAndFlush(w http.ResponseWriter, src io.Reader) error {
	rc := http.NewResponseController(w)
	buf := make([]byte, 32*1024)
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			rc.Flush() // best effort: ErrNotSupported is harmless here
		}
		if rerr != nil {
			if rerr == io.EOF {
				return nil
			}
			return rerr
		}
	}
}

// PathRewrite handles path rewriting rules
type PathRewrite struct {
	Pattern *regexp.Regexp
	Target  string
}

// hopHeaders are connection-scoped (RFC 9110 section 7.6.1) and must not be
// forwarded by a proxy. The header is "Trailer"; "Trailers" is a TE value.
var hopHeaders = []string{
	"Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Proxy-Connection",
	"TE",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
}

// removeHopByHop deletes the standard hop-by-hop headers plus any header the
// sender named in Connection (e.g. "Connection: X-Session-Token"), which is
// how a client or origin marks a custom header as meant for this hop only.
func removeHopByHop(h http.Header) {
	for _, v := range h.Values("Connection") {
		for _, name := range strings.Split(v, ",") {
			if name = strings.TrimSpace(name); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range hopHeaders {
		h.Del(name)
	}
}
