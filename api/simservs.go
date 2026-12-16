package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"vectorcore-tas/internal/mgmt"
	"vectorcore-tas/roles/tas/simservs"
	"vectorcore-tas/roles/tas/store"
)

// Users' supplementary service settings, for the operator: TS 24.604 §4.5.0
// NOTE "Other possibilities for user configuration, such as web-based
// provisioning or pre-provisioning by the operator are outside the scope of
// the present document, but are not precluded." The phones' own Ut (XCAP,
// TS 24.623) is M2.2.

// SimservsDoc is one user's document.
type SimservsDoc struct {
	User     string    `json:"user" doc:"The key the document is stored under: tel:+<number> for a telephone number, else sip:<user>@<host>."`
	ETag     string    `json:"etag" doc:"Changes with each change; give it in If-Match to change only this version."`
	Updated  time.Time `json:"updated"`
	Document string    `json:"document" doc:"The simservs XML document (TS 24.623 §6.2)."`
}

// SimservsUsers lists the users with a document.
type SimservsUsers struct {
	Users []string `json:"users"`
}

type userPath struct {
	User string `path:"user" doc:"A public user identity: tel:+15550100, sip:+15550100@ims.example.net or sip:alice@ims.example.net."`
}

type simservsPut struct {
	User    string `path:"user" doc:"A public user identity, as for GET."`
	IfMatch string `header:"If-Match" doc:"Change only if the stored document has this etag (* for any)."`
	Body    struct {
		Document string `json:"document" doc:"The simservs XML document (TS 24.623 §6.2)." maxLength:"1048576"`
	}
}

type simservsDelete struct {
	User    string `path:"user" doc:"A public user identity, as for GET."`
	IfMatch string `header:"If-Match" doc:"Remove only if the stored document has this etag."`
}

// SimservsTry is a call to try the settings with.
type SimservsTry struct {
	Event        string   `json:"event" enum:"setup,busy,no-answer,not-reachable" doc:"The moment of the call: setup (when it arrives), busy (the phone answered 486), no-answer (the no-reply timer ran out), not-reachable (no answer or 408/500/503 without ringing)."`
	Unregistered bool     `json:"unregistered,omitempty" doc:"The user is not registered (P-Served-User regstate=unreg)."`
	Media        []string `json:"media,omitempty" doc:"Media types the call offers (SDP m= lines), such as audio and video."`
	Anonymous    bool     `json:"anonymous,omitempty" doc:"The caller withholds the identity."`
}

// SimservsTrial is what the call forwarding module would do.
type SimservsTrial struct {
	Found        bool   `json:"found" doc:"The user has readable settings of their own."`
	Active       bool   `json:"active" doc:"Call forwarding is switched on."`
	Rule         string `json:"rule,omitempty" doc:"The rule that applies."`
	Default      bool   `json:"default,omitempty" doc:"The rule is an operator default (mmtel.voicemail.defaults), not one of the user's own."`
	Target       string `json:"target,omitempty" doc:"Its target as stored."`
	RequestURI   string `json:"request_uri,omitempty" doc:"The Request-URI the forwarded INVITE would carry."`
	Cause        string `json:"cause,omitempty" doc:"The cause value (RFC 4458)."`
	NoReplyTimer int    `json:"no_reply_timer,omitempty" doc:"Seconds of ringing before forwarding on no reply; 0 when not waited for."`
	Note         string `json:"note,omitempty" doc:"Why nothing is forwarded, or a problem."`
}

var tryEvents = map[string]simservs.Event{"setup": simservs.Setup, "busy": simservs.Busy,
	"no-answer": simservs.NoAnswer, "not-reachable": simservs.NotReachable}

func (p TAS) store() (*store.Store, error) {
	if p.Core == nil || p.Core.Store() == nil {
		return nil, huma.Error503ServiceUnavailable("no settings store (mmtel.store)")
	}
	return p.Core.Store(), nil
}

func key(user string) (string, error) {
	k, ok := store.Key(user)
	if !ok {
		return "", huma.Error400BadRequest("not a SIP, SIPS or tel URI: " + user)
	}
	return k, nil
}

func storeErr(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return huma.Error404NotFound("no document for this user")
	case errors.Is(err, store.ErrPrecondition):
		return huma.Error412PreconditionFailed("If-Match does not match the stored document")
	}
	return huma.Error500InternalServerError(err.Error())
}

func registerSimservs(a huma.API, p TAS) {
	base := mgmt.BasePath + "/simservs"
	huma.Get(a, base, func(ctx context.Context, _ *struct{}) (*struct{ Body SimservsUsers }, error) {
		s, err := p.store()
		if err != nil {
			return nil, err
		}
		u, err := s.Users(ctx)
		if err != nil {
			return nil, storeErr(err)
		}
		return &struct{ Body SimservsUsers }{SimservsUsers{Users: u}}, nil
	}, func(o *huma.Operation) { o.Description = "The users that have supplementary service settings." })

	huma.Get(a, base+"/{user}", func(ctx context.Context, in *userPath) (*struct{ Body SimservsDoc }, error) {
		s, err := p.store()
		if err != nil {
			return nil, err
		}
		k, err := key(in.User)
		if err != nil {
			return nil, err
		}
		d, err := s.Get(ctx, k)
		if err != nil {
			return nil, storeErr(err)
		}
		return &struct{ Body SimservsDoc }{SimservsDoc{d.User, d.ETag, d.Updated, string(d.XML)}}, nil
	}, func(o *huma.Operation) { o.Description = "A user's supplementary service settings." })

	huma.Put(a, base+"/{user}", func(ctx context.Context, in *simservsPut) (*struct{ Body SimservsDoc }, error) {
		s, err := p.store()
		if err != nil {
			return nil, err
		}
		k, err := key(in.User)
		if err != nil {
			return nil, err
		}
		if err := simservs.Check([]byte(in.Body.Document)); err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
		if _, err := s.Put(ctx, k, []byte(in.Body.Document), in.IfMatch); err != nil {
			return nil, storeErr(err)
		}
		d, err := s.Get(ctx, k)
		if err != nil {
			return nil, storeErr(err)
		}
		return &struct{ Body SimservsDoc }{SimservsDoc{d.User, d.ETag, d.Updated, string(d.XML)}}, nil
	}, func(o *huma.Operation) {
		o.Description = "Sets a user's supplementary service settings: a whole simservs document. Used from the next call."
	})

	huma.Post(a, base+"/{user}/try", func(_ context.Context, in *struct {
		User string `path:"user" doc:"A public user identity, as for GET."`
		Body SimservsTry
	}) (*struct{ Body SimservsTrial }, error) {
		if _, err := p.store(); err != nil {
			return nil, err
		}
		if _, err := key(in.User); err != nil {
			return nil, err
		}
		call := simservs.Call{Event: tryEvents[in.Body.Event], Unregistered: in.Body.Unregistered,
			Media: in.Body.Media, Anonymous: in.Body.Anonymous}
		tr, err := p.Core.TryCDIV(in.User, call)
		if err != nil {
			return nil, huma.Error503ServiceUnavailable(err.Error())
		}
		return &struct{ Body SimservsTrial }{SimservsTrial{Found: tr.Found, Active: tr.Active, Rule: tr.Rule,
			Default: tr.Default, Target: tr.Target, RequestURI: tr.RequestURI, Cause: tr.Cause, NoReplyTimer: tr.NoReplyTimer,
			Note: tr.Note}}, nil
	}, func(o *huma.Operation) {
		o.Description = "Says what call forwarding would do for a call to this user, without making one: the same rule choice, cause and Request-URI as a real call."
		o.DefaultStatus = http.StatusOK
	})

	huma.Delete(a, base+"/{user}", func(ctx context.Context, in *simservsDelete) (*struct{}, error) {
		s, err := p.store()
		if err != nil {
			return nil, err
		}
		k, err := key(in.User)
		if err != nil {
			return nil, err
		}
		if err := s.Delete(ctx, k, in.IfMatch); err != nil {
			return nil, storeErr(err)
		}
		return nil, nil
	}, func(o *huma.Operation) {
		o.Description = "Removes a user's supplementary service settings."
		o.DefaultStatus = http.StatusNoContent
	})
}
