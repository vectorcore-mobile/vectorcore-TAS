package api

import (
	"context"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"vectorcore-tas/internal/mgmt"
	"vectorcore-tas/roles/tas"
)

// ChargingStatus is the charging module (Ro, TS 32.299). Counters are totals
// since start.
type ChargingStatus struct {
	Enabled     bool       `json:"enabled"`
	Active      int        `json:"active" doc:"Calls in progress."`
	Calls       uint64     `json:"calls" doc:"Calls let through."`
	Refused     uint64     `json:"refused" doc:"Calls refused: no credit, no account, or no answer from the OCS."`
	Stopped     uint64     `json:"stopped" doc:"Calls ended during the call: the credit ran out, the OCS asked for it, or it did not answer."`
	Uncharged   uint64     `json:"uncharged" doc:"Calls that went on uncharged because no OCS answered (failure_handling continue)."`
	OCSFailures uint64     `json:"ocs_failures" doc:"Requests no OCS answered."`
	LastAnswer  *time.Time `json:"last_answer,omitempty" doc:"When the OCS last answered; absent: not since the start."`
	OCS         string     `json:"ocs,omitempty" doc:"The Diameter name of the OCS that answered last."`
	LastFailure *time.Time `json:"last_failure,omitempty" doc:"When a request last went without an answer; absent: never since the start."`
}

// ChargedCalls is the calls of the charging module in progress.
type ChargedCalls struct {
	Enabled bool          `json:"enabled"`
	Calls   []ChargedCall `json:"calls" nullable:"false" doc:"The oldest first."`
}

// ChargedCall is one call. A forwarded call is two: the caller's, and the part
// the forwarding user pays.
type ChargedCall struct {
	ID         string     `json:"id"`
	Payer      string     `json:"payer" doc:"The user who pays (P-Served-User)."`
	Forwarding bool       `json:"forwarding" doc:"The payer forwarded the call and pays for that part."`
	To         string     `json:"to" doc:"The address called; for a forwarded part, where it was forwarded to."`
	Started    time.Time  `json:"started"`
	Answered   *time.Time `json:"answered,omitempty" doc:"Absent while it rings."`
	Controlled bool       `json:"controlled" doc:"False: the OCS limits no time; the call may be uncharged."`
	Granted    uint32     `json:"granted_seconds" doc:"The time the OCS allowed so far, from the answer on."`
	Final      bool       `json:"final" doc:"The credit is used up with this time: the call ends then."`
	Session    string     `json:"session" doc:"Session-Id on Ro, to find the call in the log and in the OCS."`
	CallID     string     `json:"call_id" doc:"Call-ID on the payer's side."`
}

func (p TAS) charging() (s ChargingStatus) {
	if p.Core == nil {
		return s
	}
	h, on := p.Core.OCS()
	c := &p.Core.Counters
	return ChargingStatus{Enabled: on, Active: len(p.Core.Calls()), Calls: c.ChargedCalls.Load(), Refused: c.ChargingRefused.Load(),
		Stopped: c.ChargingStopped.Load(), Uncharged: h.Uncharged, OCSFailures: h.Failures,
		LastAnswer: when(h.LastAnswer), OCS: h.From, LastFailure: when(h.LastFailure)}
}

// when is nil for the zero time.
func when(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (p TAS) chargedCalls() ChargedCalls {
	out := ChargedCalls{Calls: []ChargedCall{}}
	if p.Core == nil {
		return out
	}
	_, out.Enabled = p.Core.OCS()
	for _, c := range p.Core.Calls() {
		out.Calls = append(out.Calls, chargedCall(c))
	}
	return out
}

func chargedCall(c tas.ChargedCall) ChargedCall {
	return ChargedCall{ID: c.ID, Payer: c.Payer, Forwarding: c.Forwarding, To: c.Target, Started: c.Started,
		Answered: when(c.Answered), Controlled: c.Controlled, Granted: c.Allowance.Seconds, Final: c.Allowance.Final,
		Session: c.Session, CallID: c.CallID}
}

func registerCharging(a huma.API, p TAS) {
	huma.Get(a, mgmt.BasePath+"/charging", func(context.Context, *struct{}) (*struct{ Body ChargedCalls }, error) {
		return &struct{ Body ChargedCalls }{p.chargedCalls()}, nil
	}, func(o *huma.Operation) { o.Description = "The charged calls in progress." })
}
