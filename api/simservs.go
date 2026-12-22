package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"vectorcore-tas/internal/mgmt"
	"vectorcore-tas/roles/tas"
	"vectorcore-tas/roles/tas/simservs"
	"vectorcore-tas/roles/tas/store"
)

// Users' supplementary service settings, for the operator: TS 24.604 §4.5.0
// NOTE "Other possibilities for user configuration, such as web-based
// provisioning or pre-provisioning by the operator are outside the scope of
// the present document, but are not precluded." The phones' own Ut (XCAP,
// TS 24.623) is M2.2.

// SimservsDoc is one user's settings, as held in the HSS (Sh repository data,
// TS 29.364; docs/plans/m2-sh.md).
type SimservsDoc struct {
	User     string       `json:"user" doc:"The key the settings are held under: tel:+<number> for a telephone number, else sip:<user>@<host>."`
	ETag     string       `json:"etag" doc:"The HSS Sequence Number of the data; give it in If-Match to change only this version."`
	Document string       `json:"document" doc:"The simservs XML document (TS 24.623 §6.2) with the services the TAS stores for the user: call forwarding, barring, call waiting and caller ID restriction; empty when the user's data has none."`
	Operator OperatorPart `json:"operator" doc:"The operator part of call forwarding in the HSS (TS 29.364 §7.2.8.2)."`
	// Barring are the operator parts of communication barring.
	Barring BarringParts `json:"barring" doc:"The operator parts of incoming and outgoing barring in the HSS (TS 29.364 §7.2.11.2)."`
	// CWNotifyCaller is the operator part of communication waiting.
	CWNotifyCaller *bool `json:"cw_notify_caller,omitempty" doc:"Callers are told that their call is waiting: the operator option in the HSS (TS 29.364 §7.2.9.2.2). Absent when the HSS does not say: mmtel.communication_waiting.notify_caller decides."`
}

// BarringParts are operator-incoming-communication-barring and
// operator-outgoing-communication-barring (TS 29.364 §7.2.11.2).
type BarringParts struct {
	Incoming BarringPart `json:"incoming"`
	Outgoing BarringPart `json:"outgoing"`
}

// BarringPart is one of them.
type BarringPart struct {
	Present    bool `json:"present" doc:"The HSS has this operator part; without one, mmtel.barring.authorized_when_absent decides."`
	Authorized bool `json:"authorized" doc:"The operator has authorized this barring for the user."`
}

// OperatorPart is operator-communication-diversion (TS 29.364 §7.2.8.2).
type OperatorPart struct {
	Present       bool `json:"present" doc:"The HSS has an operator part for call forwarding; without one, mmtel.cdiv.authorized_when_absent decides."`
	Authorized    bool `json:"authorized" doc:"The operator has authorized call forwarding for the user."`
	MaxDiversions int  `json:"max_diversions,omitempty" doc:"The user's diversion limit; 0: mmtel.cdiv.max_diversions."`
	NoReplyTimer  int  `json:"no_reply_timer,omitempty" doc:"The user's default no-reply timer in seconds; 0: mmtel.cdiv.no_reply_timer."`
}

func docOf(d store.Doc) SimservsDoc {
	o := d.Operator
	return SimservsDoc{User: d.User, ETag: d.ETag, Document: string(d.XML),
		Operator: OperatorPart{Present: o.Present, Authorized: o.Authorized, MaxDiversions: o.MaxDiversions, NoReplyTimer: o.NoReplyTimer},
		Barring: BarringParts{Incoming: BarringPart{d.Barring.Incoming.Present, d.Barring.Incoming.Authorized},
			Outgoing: BarringPart{d.Barring.Outgoing.Present, d.Barring.Outgoing.Authorized}},
		CWNotifyCaller: d.CWNotifyCaller}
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

// BarringTry is a call to try the barring settings with.
type BarringTry struct {
	Direction string   `json:"direction" enum:"incoming,outgoing" doc:"incoming: a call to the user; outgoing: a call the user makes."`
	Party     string   `json:"party,omitempty" doc:"The other party. Outgoing: the number as dialled, or a URI. Incoming: the caller's identity as a URI; empty when the network asserts none."`
	Anonymous bool     `json:"anonymous,omitempty" doc:"Incoming: the caller withholds the identity (Privacy id)."`
	Diverted  bool     `json:"diverted,omitempty" doc:"Incoming: the call was forwarded to the user."`
	Media     []string `json:"media,omitempty" doc:"Media types the call offers (SDP m= lines), such as audio and video."`
}

// BarringTrial is what barring would do.
type BarringTrial struct {
	Barred     bool   `json:"barred"`
	Code       int    `json:"code,omitempty" doc:"The answer to the caller: 603 (barred) or 433 (anonymous call rejected)."`
	Rule       string `json:"rule,omitempty" doc:"A rule that bars the call."`
	RequestURI string `json:"request_uri,omitempty" doc:"Outgoing: the called party after local numbering, as the rules see it."`
	Note       string `json:"note,omitempty" doc:"Why the call is not barred."`
}

var tryEvents = map[string]simservs.Event{"setup": simservs.Setup, "busy": simservs.Busy,
	"no-answer": simservs.NoAnswer, "not-reachable": simservs.NotReachable}

func (p TAS) store() (*store.Store, error) {
	if p.Core == nil || p.Core.Store() == nil {
		return nil, huma.Error503ServiceUnavailable("the mmtel module is off")
	}
	return p.Core.Store(), nil
}

func checkUser(user string) error {
	if _, ok := store.Key(user); !ok {
		return huma.Error400BadRequest("not a SIP, SIPS or tel URI: " + user)
	}
	return nil
}

func storeErr(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return huma.Error404NotFound("the HSS has no settings for this user")
	case errors.Is(err, store.ErrUnknownUser):
		return huma.Error404NotFound("the HSS does not know this identity: " + err.Error())
	case errors.Is(err, store.ErrPrecondition):
		return huma.Error412PreconditionFailed("If-Match does not match the data in the HSS, or another change came first: " + err.Error())
	case errors.Is(err, store.ErrNotAuthorized):
		return huma.Error403Forbidden(err.Error())
	case errors.Is(err, store.ErrOtherServices):
		return huma.Error422UnprocessableEntity(err.Error())
	case errors.Is(err, store.ErrUnavailable):
		return huma.Error503ServiceUnavailable(err.Error())
	}
	return huma.Error500InternalServerError(err.Error())
}

func registerSimservs(a huma.API, p TAS) {
	base := mgmt.BasePath + "/simservs"
	huma.Get(a, base+"/{user}", func(ctx context.Context, in *userPath) (*struct{ Body SimservsDoc }, error) {
		s, err := p.store()
		if err != nil {
			return nil, err
		}
		if err := checkUser(in.User); err != nil {
			return nil, err
		}
		d, err := s.Get(ctx, in.User)
		if err != nil {
			return nil, storeErr(err)
		}
		return &struct{ Body SimservsDoc }{docOf(d)}, nil
	}, func(o *huma.Operation) { o.Description = "A user's supplementary service settings, read from the HSS." })

	huma.Put(a, base+"/{user}", func(ctx context.Context, in *simservsPut) (*struct{ Body SimservsDoc }, error) {
		s, err := p.store()
		if err != nil {
			return nil, err
		}
		if err := checkUser(in.User); err != nil {
			return nil, err
		}
		if err := simservs.Check([]byte(in.Body.Document)); err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
		if _, err := s.Put(ctx, in.User, []byte(in.Body.Document), in.IfMatch); err != nil {
			return nil, storeErr(err)
		}
		d, err := s.Get(ctx, in.User)
		if err != nil {
			return nil, storeErr(err)
		}
		return &struct{ Body SimservsDoc }{docOf(d)}, nil
	}, func(o *huma.Operation) {
		o.Description = "Sets a user's settings in the HSS from a simservs document. Each service in it (communication-diversion, incoming-communication-barring, outgoing-communication-barring, communication-waiting, originating-identity-presentation-restriction) replaces the stored one; a service it does not hold stays as it is, so barring is switched off with an empty ruleset or active=false. Used from the next call."
	})

	huma.Post(a, base+"/{user}/try", func(_ context.Context, in *struct {
		User string `path:"user" doc:"A public user identity, as for GET."`
		Body SimservsTry
	}) (*struct{ Body SimservsTrial }, error) {
		if _, err := p.store(); err != nil {
			return nil, err
		}
		if err := checkUser(in.User); err != nil {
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

	huma.Post(a, base+"/{user}/try-barring", func(_ context.Context, in *struct {
		User string `path:"user" doc:"A public user identity, as for GET."`
		Body BarringTry
	}) (*struct{ Body BarringTrial }, error) {
		if _, err := p.store(); err != nil {
			return nil, err
		}
		if err := checkUser(in.User); err != nil {
			return nil, err
		}
		b := in.Body
		if b.Direction == "incoming" && b.Party != "" {
			if err := checkUser(b.Party); err != nil {
				return nil, err
			}
		}
		tr, err := p.Core.TryBarring(in.User, tas.BarringTry{Outgoing: b.Direction == "outgoing", Party: b.Party,
			Anonymous: b.Anonymous, Diverted: b.Diverted, Media: b.Media})
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &struct{ Body BarringTrial }{BarringTrial(tr)}, nil
	}, func(o *huma.Operation) {
		o.Description = "Says what barring would do with a call to or from this user, without making one: the same evaluation as a real call."
		o.DefaultStatus = http.StatusOK
	})

	huma.Delete(a, base+"/{user}", func(ctx context.Context, in *simservsDelete) (*struct{}, error) {
		s, err := p.store()
		if err != nil {
			return nil, err
		}
		if err := checkUser(in.User); err != nil {
			return nil, err
		}
		if err := s.Delete(ctx, in.User, in.IfMatch); err != nil {
			return nil, storeErr(err)
		}
		return nil, nil
	}, func(o *huma.Operation) {
		o.Description = "Removes a user's call forwarding settings from the HSS. The operator part stays; the data goes when nothing else is left (docs/plans/m2-sh.md decision 9)."
		o.DefaultStatus = http.StatusNoContent
	})
}
