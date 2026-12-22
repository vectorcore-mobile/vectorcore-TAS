// Package ut is the TAS's side of the Ut reference point (TS 24.623 V17.2.0):
// the user's simservs document as XCAP sees it, and the XCAP operations on
// it, read from and written to the store (the HSS over Sh). The HTTP server
// in front of it is elsewhere.
package ut

import (
	"context"
	"errors"
	"fmt"

	"vectorcore-tas/internal/xcap"
	"vectorcore-tas/roles/tas/simservs"
	"vectorcore-tas/roles/tas/store"
)

// Store is what the operations need of the store.
type Store interface {
	Get(ctx context.Context, user string) (store.Doc, error)
	Replace(ctx context.Context, user string, simservsDoc []byte, ifMatch string) (string, error)
}

// MIME types of the answers (RFC 4825 §8.3; TS 24.623 §6.2).
const (
	TypeDocument  = simservs.MIMEType
	TypeElement   = "application/xcap-el+xml"
	TypeAttribute = "application/xcap-att+xml"
)

// Errors, beyond the store's (store.ErrPrecondition, store.ErrUnavailable,
// store.ErrUnknownUser) and xcap's (xcap.ErrNoMatch, xcap.ErrNamespace,
// xcap.ErrUnsupported, *xcap.Conflict).
var (
	// ErrPreconditionView: If-Match names another version than the one the
	// change was made to (RFC 4825 §7.11): 412.
	ErrPreconditionView = fmt.Errorf("ut: %w", store.ErrPrecondition)
	// ErrWholeDocument: PUT or DELETE of the whole document is not built.
	ErrWholeDocument = errors.New("ut: the whole document cannot be replaced or removed")
)

// Answer is a successful answer.
type Answer struct {
	Body        []byte // nil: none (PUT, DELETE)
	ContentType string
	ETag        string // RFC 4825 §8.5: of the whole document
	Created     bool   // a PUT made a new element (201)
	NotModified bool   // a GET whose If-None-Match names the document's version (304)
}

// Cond is the conditions of a request (RFC 4825 §7.11, §8.2.6: If-Match and
// If-None-Match, RFC 9110 §13.1.1, §13.1.2): entity tags without quotes, or
// "*". Nil: the header is absent.
type Cond struct {
	IfMatch, IfNoneMatch []string
}

// ok applies the conditions to the version etag of the document (store.NoData:
// the user has none, so "*" does not match). For a GET a failed If-None-Match
// is "not modified"; for a change it is a failed precondition.
func (c Cond) ok(etag string) (match, noneMatch bool) {
	has := func(l []string) bool {
		for _, v := range l {
			if v == etag || (v == "*" && etag != store.NoData) {
				return true
			}
		}
		return false
	}
	return c.IfMatch == nil || has(c.IfMatch), c.IfNoneMatch == nil || !has(c.IfNoneMatch)
}

// Ops are the XCAP operations on users' simservs documents.
type Ops struct {
	Store Store
}

// view is the user's document as XCAP sees it, and its entity tag.
func (o *Ops) view(ctx context.Context, user string) ([]byte, string, error) {
	d, err := o.Store.Get(ctx, user)
	var stored []byte
	etag := store.NoData
	switch {
	case errors.Is(err, store.ErrNotFound):
		// IR.92 §2.3.2: a 404 for the document makes the UE try another
		// identity; a user the HSS knows without data gets the starting
		// document.
	case err != nil:
		return nil, "", err
	default:
		stored, etag = d.XML, d.ETag
	}
	v, err := simservs.UtView(stored)
	if err != nil {
		return nil, "", fmt.Errorf("ut: the stored settings of %s: %w", user, err)
	}
	return v, etag, nil
}

// Get answers a GET (RFC 4825 §8.3).
func (o *Ops) Get(ctx context.Context, user string, node *xcap.Selector, c Cond) (Answer, error) {
	doc, etag, err := o.view(ctx, user)
	if err != nil {
		return Answer{}, err
	}
	switch match, none := c.ok(etag); {
	case !match:
		return Answer{}, ErrPreconditionView
	case !none:
		return Answer{ETag: etag, NotModified: true}, nil
	}
	if node == nil {
		return Answer{Body: doc, ContentType: TypeDocument, ETag: etag}, nil
	}
	b, attr, err := xcap.Get(doc, node)
	if err != nil {
		return Answer{}, err
	}
	t := TypeElement
	if attr {
		t = TypeAttribute
	}
	return Answer{Body: b, ContentType: t, ETag: etag}, nil
}

// Put answers a PUT of an element (RFC 4825 §8.2); ifMatch is the request's
// If-Match ("" none). The Content-Type is the caller's to check (§8.2.2).
func (o *Ops) Put(ctx context.Context, user string, node *xcap.Selector, body []byte, c Cond) (Answer, error) {
	if node == nil {
		// OPEN: RFC 4825 §8.2.3/§8.2.4 — a whole-document PUT is not built;
		// the captured iPhone never sends one (temp/xcap/XCAP-01..09).
		return Answer{}, ErrWholeDocument
	}
	created := false
	a, err := o.change(ctx, user, c, func(doc []byte) ([]byte, error) {
		_, _, err := xcap.Get(doc, node)
		created = errors.Is(err, xcap.ErrNoMatch)
		return xcap.Put(doc, node, body)
	})
	a.Created = err == nil && created
	return a, err
}

// Delete answers a DELETE of an element (RFC 4825 §8.4).
func (o *Ops) Delete(ctx context.Context, user string, node *xcap.Selector, c Cond) (Answer, error) {
	if node == nil {
		// OPEN: RFC 4825 §8.4 — a whole-document DELETE is not built.
		return Answer{}, ErrWholeDocument
	}
	return o.change(ctx, user, c, func(doc []byte) ([]byte, error) { return xcap.Delete(doc, node) })
}

// change applies an operation to the user's document and stores the result.
func (o *Ops) change(ctx context.Context, user string, c Cond, op func([]byte) ([]byte, error)) (Answer, error) {
	doc, etag, err := o.view(ctx, user)
	if err != nil {
		return Answer{}, err
	}
	// RFC 4825 §7.11: the change is made to the version the request names;
	// it is made to the one the view was built from, so the conditions are
	// applied to that one.
	if match, none := c.ok(etag); !match || !none {
		return Answer{}, ErrPreconditionView
	}
	out, err := op(doc)
	if err != nil {
		return Answer{}, err
	}
	// TS 24.623 §6.2, authorization policies: 409.
	if err := simservs.CheckOwnerChange(doc, out); err != nil {
		return Answer{}, &xcap.Conflict{Kind: "constraint-failure", Phrase: err.Error()}
	}
	// RFC 4825 §8.2.5: the result must meet the application usage's schema
	// and constraints (TS 24.623 §6.2; TS 24.623 §5.3.2.4: 409).
	if err := simservs.Check(out); err != nil {
		return Answer{}, &xcap.Conflict{Kind: "schema-validation-error", Phrase: err.Error()}
	}
	stored, err := simservs.FromUtView(out)
	if err != nil {
		return Answer{}, &xcap.Conflict{Kind: "schema-validation-error", Phrase: err.Error()}
	}
	// The store checks the entity tag the view was built from against the
	// HSS, so a change made elsewhere meanwhile is not overwritten.
	tag, err := o.Store.Replace(ctx, user, stored, etag)
	switch {
	case errors.Is(err, simservs.ErrNotAuthorized), errors.Is(err, simservs.ErrOtherServices),
		errors.Is(err, simservs.ErrCannotRemove):
		// TS 24.623 §5.3.2.4: a service not provisioned, or a change that
		// breaks a constraint: 409.
		return Answer{}, &xcap.Conflict{Kind: "constraint-failure", Phrase: err.Error()}
	case err != nil:
		return Answer{}, err
	}
	return Answer{ETag: tag}, nil
}
