package api

import (
	"context"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"vectorcore-tas/internal/mgmt"
	"vectorcore-tas/roles/tas/conference"
)

// ConferenceStatus is the conference service. Counters are totals since start.
type ConferenceStatus struct {
	Enabled   bool   `json:"enabled"`
	Active    int    `json:"active" doc:"Conferences in progress."`
	Created   uint64 `json:"created" doc:"Conferences created."`
	Refused   uint64 `json:"refused" doc:"Requests to the conference factory or a conference refused."`
	Joined    uint64 `json:"joined" doc:"Parties brought into a conference, creators not counted."`
	NotJoined uint64 `json:"not_joined" doc:"Parties that could not be brought in: no answer, busy, refused."`
}

// ConferenceList is the conferences in progress.
type ConferenceList struct {
	Enabled        bool             `json:"enabled"`
	MaxParties     int              `json:"max_parties" doc:"The largest conference, its creator included (mmtel.conference.max_parties); 0 when off."`
	EndWithCreator bool             `json:"end_when_creator_leaves" doc:"A conference ends for everybody when its creator leaves."`
	Conferences    []ConferenceInfo `json:"conferences" nullable:"false" doc:"The oldest first."`
}

// ConferenceInfo is one conference.
type ConferenceInfo struct {
	ID      string            `json:"id" doc:"The user part of the conference URI."`
	Created time.Time         `json:"created"`
	Parties []ConferenceParty `json:"parties" nullable:"false" doc:"Who is in it or being brought in, in the order they came."`
}

// ConferenceParty is one party of a conference.
type ConferenceParty struct {
	URI     string          `json:"uri"`
	Creator bool            `json:"creator"`
	Status  string          `json:"status" enum:"dialing-in,dialing-out,connected,on-hold" doc:"As in RFC 4575 5.7.3."`
	Audio   ConferenceAudio `json:"audio"`
}

// ConferenceAudio is the audio between a party and the TAS.
type ConferenceAudio struct {
	Codec    string `json:"codec,omitempty" doc:"Empty until it is negotiated."`
	Received uint64 `json:"received" doc:"Packets from the party. A connected party with 0 has never been heard."`
	Sent     uint64 `json:"sent" doc:"Packets to the party."`
	Refused  uint64 `json:"refused" doc:"Packets not from the party, or not readable."`
	Late     uint64 `json:"late" doc:"Packets that came too late to be played."`
	Lost     int64  `json:"lost" doc:"Packets from the party lost on the network (RFC 3550 A.3)."`
	JitterMS int64  `json:"jitter_ms" doc:"Variation of the arrival times (RFC 3550 6.4.1), in milliseconds."`
}

func (p TAS) conferences() ConferenceList {
	out := ConferenceList{Conferences: []ConferenceInfo{}}
	if p.Conferences == nil {
		return out
	}
	out.Enabled = true
	out.MaxParties, out.EndWithCreator = p.Conferences.Limits()
	for _, c := range p.Conferences.List() {
		out.Conferences = append(out.Conferences, conferenceInfo(c))
	}
	return out
}

func conferenceInfo(c conference.Info) ConferenceInfo {
	i := ConferenceInfo{ID: c.ID, Created: c.Created, Parties: []ConferenceParty{}}
	for _, x := range c.Parties {
		a := x.Audio
		i.Parties = append(i.Parties, ConferenceParty{URI: x.URI, Creator: x.Creator, Status: x.Status,
			Audio: ConferenceAudio{Codec: a.Codec, Received: a.Received, Sent: a.Sent, Refused: a.Refused, Late: a.Late,
				Lost: a.Lost, JitterMS: a.Jitter.Milliseconds()}})
	}
	return i
}

func registerConferences(a huma.API, p TAS) {
	base := mgmt.BasePath + "/conferences"
	huma.Get(a, base, func(context.Context, *struct{}) (*struct{ Body ConferenceList }, error) {
		return &struct{ Body ConferenceList }{p.conferences()}, nil
	}, func(o *huma.Operation) { o.Description = "The conferences in progress." })
	huma.Delete(a, base+"/{id}", func(_ context.Context, in *struct {
		ID string `path:"id" doc:"The id of a conference in the list."`
	}) (*struct{}, error) {
		if p.Conferences == nil {
			return nil, huma.Error503ServiceUnavailable("conferences are off")
		}
		if !p.Conferences.End(in.ID, "ended by the operator") {
			return nil, huma.Error404NotFound("no such conference; it may have ended meanwhile")
		}
		return nil, nil
	}, func(o *huma.Operation) { o.Description = "Ends a conference: every party is hung up." })
}
