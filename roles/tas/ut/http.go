package ut

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"vectorcore-tas/internal/xcap"
	"vectorcore-tas/roles/tas/quirks"
	"vectorcore-tas/roles/tas/simservs"
	"vectorcore-tas/roles/tas/store"
)

// Settings are the XCAP server's settings that may change while it runs.
type Settings struct {
	// Root is the path of the XCAP root URI (RFC 4825 §6.1), e.g. "/".
	Root string
	// Allowed are the address ranges requests may come from; others get 403
	// (docs/plans/m2.2-xcap.md decision 4), with a login (Server.GBA) too.
	Allowed []netip.Prefix
	// MaxBody is the largest request body taken, in bytes; larger: 413.
	MaxBody int64
	// DocumentTypeForElements is the quirk of quirks.ElementPutType.
	DocumentTypeForElements bool
	// NameInXUI is the quirk of quirks.XUI.
	NameInXUI bool
	// GBAProbe answers every request with the GBA challenge (gbaprobe.go).
	GBAProbe bool
	// AnswerTimeout bounds the work for one request (the HSS's answers).
	AnswerTimeout time.Duration
}

// Counters are totals since start.
type Counters struct {
	Requests     atomic.Uint64 // requests received
	Changes      atomic.Uint64 // PUT and DELETE that changed the settings
	Forbidden    atomic.Uint64 // 403: source address not allowed
	NotFound     atomic.Uint64 // 404
	Conflicts    atomic.Uint64 // 409
	Precondition atomic.Uint64 // 412
	Unsupported  atomic.Uint64 // 405, 413, 415, 501
	Failed       atomic.Uint64 // 5xx: the HSS could not be asked, or a fault here
}

// Server is the XCAP server (the Ut reference point, TS 24.623 §5.3.2).
type Server struct {
	// GBA is the phones' login; nil: none, only the address ranges protect the
	// settings. Set it before the server listens.
	GBA      *GBA
	ops      *Ops
	log      *slog.Logger
	set      atomic.Pointer[Settings]
	Counters Counters
}

// NewServer makes the XCAP server for ops.
func NewServer(ops *Ops, s Settings, log *slog.Logger) *Server {
	x := &Server{ops: ops, log: log}
	x.Apply(s)
	return x
}

// Apply puts new settings in use.
func (x *Server) Apply(s Settings) { x.set.Store(&s) }

// IntendedIdentity is the header in which the UE names the identity it acts
// for: every captured request has it, a quoted SIP URI
// (testdata/pcaps/xcap-iphone-03.pcap frame 1).
// TS 24.109 §G.2: optional, the user identity in quotation marks. So it is
// compared with the XUI when present, not required.
const IntendedIdentity = "X-3GPP-Intended-Identity"

// answer is what is sent: a status, and the body with its type.
type answer struct {
	status int
	body   []byte
	ctype  string
	etag   string
	allow  string
	// challenge is the WWW-Authenticate value of a 401.
	challenge string
	why       string // for the log
}

func (x *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	x.Counters.Requests.Add(1)
	set := x.set.Load()
	a, user, l := x.serve(r, set)
	x.count(a.status)
	h := w.Header()
	if a.etag != "" {
		// RFC 4825 §8.5; RFC 9110 §8.8.3: an entity tag is a quoted string.
		h.Set("ETag", `"`+a.etag+`"`)
	}
	if a.allow != "" {
		h.Set("Allow", a.allow)
	}
	if a.challenge != "" {
		// Set directly: Header.Set would write "Www-Authenticate". Header names
		// have no case (RFC 7230 §3.2), but the GBA client of the Samsung A33
		// does not see the challenge then (observed by itskimffs, KimTel-Core-BSF).
		h["WWW-Authenticate"] = []string{a.challenge}
	}
	if a.ctype != "" {
		h.Set("Content-Type", a.ctype)
	}
	if l != nil {
		h.Set("Authentication-Info", x.GBA.info(l, a.body))
	}
	w.WriteHeader(a.status)
	if a.body != nil && r.Method != http.MethodHead {
		_, _ = w.Write(a.body)
	}
	lvl := slog.LevelInfo
	if a.status >= 500 {
		lvl = slog.LevelWarn
	}
	x.log.Log(r.Context(), lvl, "xcap", "from", r.RemoteAddr, "method", r.Method, "uri", r.RequestURI,
		"user", user, "status", a.status, "why", a.why)
}

func (x *Server) count(status int) {
	c := &x.Counters
	switch {
	case status == http.StatusForbidden:
		c.Forbidden.Add(1)
	case status == http.StatusNotFound:
		c.NotFound.Add(1)
	case status == http.StatusConflict:
		c.Conflicts.Add(1)
	case status == http.StatusPreconditionFailed:
		c.Precondition.Add(1)
	case status == http.StatusMethodNotAllowed, status == http.StatusRequestEntityTooLarge,
		status == http.StatusUnsupportedMediaType, status == http.StatusNotImplemented:
		c.Unsupported.Add(1)
	case status >= 500:
		c.Failed.Add(1)
	}
}

func plain(status int, why string) answer { return answer{status: status, why: why} }

// allowed reports whether the request's source address is in the ranges.
func allowed(remote string, set *Settings) bool {
	ap, err := netip.ParseAddrPort(remote)
	if err != nil {
		return false
	}
	a := ap.Addr().Unmap()
	for _, p := range set.Allowed {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// notAllowed: decision 4; TS 24.623 §5.3.2.3: 403 for a user not allowed to
// manipulate settings over XCAP.
func notAllowed() answer {
	return plain(http.StatusForbidden, "source address not in xcap.allowed_sources")
}

// serve answers r. The login is nil when none is needed, or it is refused.
func (x *Server) serve(r *http.Request, set *Settings) (answer, string, *login) {
	if set.GBAProbe {
		return x.gbaProbe(r, set), "", nil
	}
	if !allowed(r.RemoteAddr, set) {
		return notAllowed(), "", nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), set.AnswerTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	if x.GBA == nil {
		a, user := x.settings(r, set, nil)
		return a, user, nil
	}
	// The whole body first: with qop auth-int the login covers it.
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, set.MaxBody))
	if err != nil {
		return badBody(err), "", nil
	}
	l, refused := x.GBA.authenticate(ctx, r, body)
	if refused != nil {
		return *refused, "", nil
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	a, user := x.settings(r, set, l)
	return a, user, l
}

// badBody answers for a request body that could not be read.
func badBody(err error) answer {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return plain(http.StatusRequestEntityTooLarge, "body over xcap.max_body_bytes")
	}
	return plain(http.StatusBadRequest, err.Error())
}

// settings does what r asks. l is the phone's login, nil when none is needed.
func (x *Server) settings(r *http.Request, set *Settings, l *login) (answer, string) {
	switch r.Method {
	case http.MethodGet, http.MethodPut, http.MethodDelete:
	default:
		return answer{status: http.StatusMethodNotAllowed, allow: "GET, PUT, DELETE", why: "method"}, ""
	}
	ref, err := xcap.ParseRef(set.Root, r.URL.EscapedPath(), r.URL.RawQuery, simservs.NS)
	switch {
	case errors.Is(err, xcap.ErrSelector):
		if r.Method == http.MethodPut {
			// RFC 4825 §8.2.1: a node selector that is "a no-match or
			// invalid" for the parent: 409 with <no-parent>.
			return conflict(&xcap.Conflict{Kind: "no-parent", Phrase: err.Error()}), ""
		}
		// RFC 4825 §8.3, §8.4: "no-match or invalid": 404.
		return plain(http.StatusNotFound, err.Error()), ""
	case err != nil:
		return plain(http.StatusNotFound, err.Error()), ""
	case ref.AUID != simservs.AUID || ref.Global || ref.Document != simservs.Document:
		// TS 24.623 §6.2: the one application usage, its one document per
		// user (no global documents).
		return plain(http.StatusNotFound, "not the simservs document of a user"), ""
	}
	user := quirks.XUI(ref.XUI, set.NameInXUI)
	key, ok := store.Key(user)
	if !ok {
		return plain(http.StatusNotFound, "the XUI is not a SIP or tel URI"), user
	}
	if l != nil {
		// TS 24.623 §6.2, as below. Not 403: a phone "should not retry" after it
		// (§5.3.1.2.2), which is for users who may not use XCAP at all.
		own, err := x.GBA.owns(r.Context(), l.session, user, key)
		if err != nil {
			return fail(err), user
		}
		if !own {
			x.GBA.Counters.NotOwner.Add(1)
			return conflict(&xcap.Conflict{Kind: "constraint-failure", Phrase: "the settings belong to another user"}), user
		}
	}
	if v := r.Header.Get(IntendedIdentity); v != "" {
		// TS 24.623 §6.2: "Users other than the owner of the simservs XML
		// document are unauthorised to perform any operation on the document",
		// rejected with 409.
		v = strings.TrimSpace(v)
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		}
		if k, ok := store.Key(quirks.XUI(v, set.NameInXUI)); !ok || k != key {
			return conflict(&xcap.Conflict{Kind: "constraint-failure", Phrase: IntendedIdentity + " names another user"}), user
		}
	}
	cond, err := conditions(r)
	if err != nil {
		return plain(http.StatusBadRequest, err.Error()), user
	}
	ctx := r.Context()
	var a Answer
	switch r.Method {
	case http.MethodGet:
		a, err = x.ops.Get(ctx, user, ref.Node, cond)
	case http.MethodDelete:
		a, err = x.ops.Delete(ctx, user, ref.Node, cond)
	case http.MethodPut:
		if ref.Node != nil && ref.Node.Attribute == nil && !ref.Node.Namespace &&
			!quirks.ElementPutType(r.Header.Get("Content-Type"), simservs.MIMEType, set.DocumentTypeForElements) {
			// RFC 4825 §8.2.2: an element PUT must be application/xcap-el+xml.
			return plain(http.StatusUnsupportedMediaType, "Content-Type "+r.Header.Get("Content-Type")), user
		}
		body, rerr := io.ReadAll(http.MaxBytesReader(nil, r.Body, set.MaxBody))
		if rerr != nil {
			return badBody(rerr), user
		}
		a, err = x.ops.Put(ctx, user, ref.Node, body, cond)
	}
	if err != nil {
		return fail(err), user
	}
	switch {
	case a.NotModified:
		return answer{status: http.StatusNotModified, etag: a.ETag}, user
	case r.Method == http.MethodGet:
		return answer{status: http.StatusOK, body: a.Body, ctype: a.ContentType, etag: a.ETag}, user
	}
	x.Counters.Changes.Add(1)
	if a.Created {
		return answer{status: http.StatusCreated, etag: a.ETag}, user
	}
	return answer{status: http.StatusOK, etag: a.ETag}, user
}

func conflict(c *xcap.Conflict) answer {
	return answer{status: http.StatusConflict, body: c.Report(), ctype: xcap.ErrorType, why: c.Error()}
}

// fail maps an error of the operations to an answer.
func fail(err error) answer {
	var c *xcap.Conflict
	switch {
	case errors.As(err, &c):
		return conflict(c)
	case errors.Is(err, store.ErrUnknownUser), errors.Is(err, xcap.ErrNoMatch):
		// IR.92 §2.3.2: a 404 for the document makes the UE try another of
		// its identities.
		return plain(http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrPrecondition):
		return plain(http.StatusPreconditionFailed, err.Error())
	case errors.Is(err, xcap.ErrNamespace), errors.Is(err, ErrWholeDocument):
		// RFC 4825 §8.2, §8.4: 405 with Allow: GET.
		return answer{status: http.StatusMethodNotAllowed, allow: "GET", why: err.Error()}
	case errors.Is(err, xcap.ErrUnsupported):
		return plain(http.StatusNotImplemented, err.Error())
	case errors.Is(err, store.ErrUnavailable), errors.Is(err, context.DeadlineExceeded):
		return plain(http.StatusServiceUnavailable, err.Error())
	}
	return plain(http.StatusInternalServerError, err.Error())
}

// conditions reads If-Match and If-None-Match (RFC 9110 §13.1.1, §13.1.2:
// "*" or a list of entity tags; a weak tag never matches in If-Match's
// strong comparison, so it is left out there).
func conditions(r *http.Request) (Cond, error) {
	var c Cond
	var err error
	if c.IfMatch, err = etags(r.Header.Values("If-Match"), false); err != nil {
		return Cond{}, err
	}
	if c.IfNoneMatch, err = etags(r.Header.Values("If-None-Match"), true); err != nil {
		return Cond{}, err
	}
	return c, nil
}

func etags(lines []string, weakToo bool) ([]string, error) {
	if lines == nil {
		return nil, nil
	}
	out := []string{}
	for _, l := range lines {
		for _, v := range strings.Split(l, ",") {
			v = strings.TrimSpace(v)
			weak := strings.HasPrefix(v, "W/")
			v = strings.TrimPrefix(v, "W/")
			switch {
			case v == "*":
				out = append(out, v)
			case len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"':
				if !weak || weakToo {
					out = append(out, v[1:len(v)-1])
				}
			case v == "":
			default:
				return nil, fmt.Errorf("entity tag %q is not quoted", v)
			}
		}
	}
	return out, nil
}

// Listen starts serving on addr; Close with Stop.
func (x *Server) Listen(addr string, readTimeout, idleTimeout time.Duration) (*HTTP, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("xcap: %w", err)
	}
	h := &HTTP{srv: &http.Server{Handler: x, ReadTimeout: readTimeout, IdleTimeout: idleTimeout}, addr: ln.Addr().String()}
	go func() {
		if err := h.srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			x.log.Error("xcap server stopped", "err", err)
		}
	}()
	return h, nil
}

// HTTP is a running listener.
type HTTP struct {
	srv  *http.Server
	addr string
}

// Addr is the bound address.
func (h *HTTP) Addr() string { return h.addr }

// Stop shuts the listener down.
func (h *HTTP) Stop(ctx context.Context) error { return h.srv.Shutdown(ctx) }
