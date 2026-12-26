package api

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/diameter"
	"vectorcore-tas/internal/logs"
	"vectorcore-tas/internal/mgmt"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/roles/tas"
	"vectorcore-tas/roles/tas/announce"
	"vectorcore-tas/roles/tas/conference"
	"vectorcore-tas/roles/tas/ussd"
	"vectorcore-tas/roles/tas/ut"
)

// TASStatus is the TAS's state. Counters are totals since start.
type TASStatus struct {
	Role      string      `json:"role" enum:"tas"`
	Version   string      `json:"version"`
	BuildDate string      `json:"build_date"`
	StartedAt time.Time   `json:"started_at"`
	SIPListen string      `json:"sip_listen"`
	SIP       SIPCounters `json:"sip"`

	Requests uint64 `json:"requests" doc:"Requests received, ACK not counted."`
	Options  uint64 `json:"options" doc:"OPTIONS answered with 200."`
	Rejected uint64 `json:"rejected" doc:"Requests answered here with an error."`

	Numbering NumberingStatus `json:"numbering"`
	MMTel     MMTelStatus     `json:"mmtel"`
	// Conference is the conference service (CONF, TS 24.605).
	Conference ConferenceStatus `json:"conference"`
	Charging   ChargingStatus   `json:"charging"`
	// Announcements is the announcements module (TS 24.628).
	Announcements AnnouncementsStatus `json:"announcements"`
	// USSD is the USSD module (TS 24.390).
	USSD USSDStatus `json:"ussd"`
	// Diameter is the connections to the HSS (Sh) and the OCS (Ro), or to the
	// agent (DRA) before them; empty when mmtel and charging are off.
	Diameter []DiameterPeer `json:"diameter" nullable:"false"`
	XCAP     XCAPStatus     `json:"xcap"`
}

// AnnouncementsStatus is the announcements module.
type AnnouncementsStatus struct {
	Enabled  bool                 `json:"enabled"`
	Active   int                  `json:"active" doc:"Announcements in progress."`
	Played   uint64               `json:"played" doc:"Announcements played to the end, or to announcements.max_time."`
	Stopped  uint64               `json:"stopped" doc:"Announcements that ended early: the caller hung up, or was not ready in time."`
	NotReady uint64               `json:"not_ready" doc:"Of those: the caller's phone was not ready within announcements.setup_time."`
	Skipped  uint64               `json:"skipped" doc:"Failed calls with a message that was not played: the other side had played its own, or the phone cannot hear one."`
	NoMedia  uint64               `json:"no_media" doc:"Of those: no free media port."`
	Messages []AnnouncementPlayed `json:"messages" nullable:"false" doc:"The messages switched on, in the order they are tried."`
}

// AnnouncementPlayed is one message.
type AnnouncementPlayed struct {
	Name   string `json:"name"`
	Played uint64 `json:"played"`
}

// USSDStatus is the USSD module.
type USSDStatus struct {
	Enabled  bool   `json:"enabled"`
	Answered uint64 `json:"answered" doc:"Codes answered with their text."`
	Refused  uint64 `json:"refused" doc:"Codes not in the configuration or off, balances the OCS did not give, and requests that could not be read."`
	Failed   uint64 `json:"failed" doc:"Requests that ended before the answer: the phone gave up or did not confirm."`
}

// XCAPStatus is the XCAP server (Ut, TS 24.623): the phones' access to their
// settings.
type XCAPStatus struct {
	Enabled      bool   `json:"enabled"`
	Listen       string `json:"listen,omitempty"`
	Login        bool   `json:"login" doc:"Phones log in with their SIM (xcap.authentication gba)."`
	LoggedIn     int    `json:"logged_in" doc:"Logins held."`
	Challenges   uint64 `json:"challenges" doc:"401: a phone was asked to log in."`
	BadLogins    uint64 `json:"bad_logins" doc:"Logins that were wrong."`
	NotOwner     uint64 `json:"not_owner" doc:"409: a phone that logged in asked for another user's settings."`
	Requests     uint64 `json:"requests" doc:"Requests received."`
	Changes      uint64 `json:"changes" doc:"PUT and DELETE that changed a user's settings."`
	Forbidden    uint64 `json:"forbidden" doc:"403: the source address is not in xcap.allowed_sources."`
	NotFound     uint64 `json:"not_found" doc:"404."`
	Conflicts    uint64 `json:"conflicts" doc:"409: a change refused (schema, service not kept or not authorized, TS 24.623 6.2)."`
	Precondition uint64 `json:"precondition" doc:"412: the settings changed meanwhile (If-Match)."`
	Unsupported  uint64 `json:"unsupported" doc:"405, 413, 415, 501."`
	Failed       uint64 `json:"failed" doc:"5xx: the HSS could not be asked, or a fault here."`
}

// MMTelStatus is the MMTel module (call forwarding, TS 24.604).
type MMTelStatus struct {
	Enabled        bool   `json:"enabled"`
	Diverted       uint64 `json:"diverted" doc:"Calls forwarded."`
	DivertRefused  uint64 `json:"divert_refused" doc:"Calls refused at the diversion limit."`
	HSSUnavailable uint64 `json:"hss_unavailable" doc:"Calls handled as having no settings because the HSS could not be asked."`
	ICBRejected    uint64 `json:"icb_rejected" doc:"Incoming calls barred (603, TS 24.611 ICB)."`
	ACRRejected    uint64 `json:"acr_rejected" doc:"Anonymous incoming calls rejected (433, TS 24.611 ACR)."`
	OCBRejected    uint64 `json:"ocb_rejected" doc:"Outgoing calls, and calls to a barred forwarding target, barred (603, TS 24.611 OCB)."`
	CallsWaiting   uint64 `json:"calls_waiting" doc:"Ringing answers saying the call waits at a user in another call (TS 24.615)."`
	HeldUsers      int    `json:"held_users" doc:"Users whose settings are held here, subscribed to in the HSS."`
	// Voicemail and its defaults (mmtel.voicemail); empty when off.
	Voicemail         string   `json:"voicemail,omitempty" doc:"The voicemail address (mmtel.voicemail.uri); empty: no voicemail."`
	VoicemailDefaults []string `json:"voicemail_defaults,omitempty" doc:"Conditions every user forwards to voicemail unless their own settings have a rule for them."`
}

// NumberingStatus is the local numbering module.
type NumberingStatus struct {
	Enabled       bool   `json:"enabled"`
	Translated    uint64 `json:"translated" doc:"Requests whose Request-URI was translated."`
	NotTranslated uint64 `json:"not_translated" doc:"Requests passed on with the Request-URI unchanged."`
}

// TAS serves the TAS's data. SIP and Core may be nil when only the API
// description is needed.
type TAS struct {
	Version, BuildDate string
	StartedAt          time.Time
	SIP                *transport.Server
	Core               *tas.TAS
	Diameter           *diameter.Pool // nil when mmtel is off
	XCAP               *ut.Server     // nil when xcap is off
	XCAPListen         string
	Conferences        *conference.Service // nil when conferences are off
	Announcements      *announce.Service   // nil when announcements are off
	USSD               *ussd.Service
	Logs               *logs.Ring      // nil: no records shown
	Settings           *config.Manager // nil: GET and PUT /settings answer 503
}

func (p TAS) status() TASStatus {
	s := TASStatus{Role: "tas", Version: p.Version, BuildDate: p.BuildDate, StartedAt: p.StartedAt}
	if p.SIP != nil {
		c := &p.SIP.Counters
		s.SIPListen = p.SIP.Addr().String()
		s.SIP = SIPCounters{c.UDPMessages.Load(), c.TCPMessages.Load(), c.ParseErrors.Load(), c.TCPRefused.Load(), c.TCPOpen.Load()}
	}
	if p.Core != nil {
		c := &p.Core.Counters
		s.Requests, s.Options, s.Rejected = c.Requests.Load(), c.Options.Load(), c.Rejected.Load()
		s.Numbering = NumberingStatus{p.Core.NumberingEnabled(), c.Translated.Load(), c.NotTranslated.Load()}
		s.MMTel = MMTelStatus{Enabled: p.Core.MMTelEnabled(), Diverted: c.Diverted.Load(), DivertRefused: c.DivertRefused.Load(),
			HSSUnavailable: c.HSSUnavailable.Load(), ICBRejected: c.ICBRejected.Load(), ACRRejected: c.ACRRejected.Load(),
			OCBRejected: c.OCBRejected.Load(), CallsWaiting: c.CallsWaiting.Load()}
		if st := p.Core.Store(); st != nil {
			s.MMTel.HeldUsers = st.Held()
		}
		if vm, ok := p.Core.Voicemail(); ok {
			s.MMTel.Voicemail, s.MMTel.VoicemailDefaults = vm.URI, vm.Defaults
		}
	}
	s.Charging = p.charging()
	s.Announcements.Messages = []AnnouncementPlayed{}
	if a := p.Announcements; a != nil {
		c := &a.Counters
		s.Announcements = AnnouncementsStatus{Enabled: true, Active: a.Active(), Played: c.Played.Load(), Stopped: c.Stopped.Load(),
			NotReady: c.NotReady.Load(), Skipped: c.Skipped.Load(), NoMedia: c.NoMedia.Load(), Messages: s.Announcements.Messages}
		for _, n := range a.Messages() {
			s.Announcements.Messages = append(s.Announcements.Messages, AnnouncementPlayed{n, c.ByName[n].Load()})
		}
	}
	if v := p.USSD; v != nil {
		s.USSD = USSDStatus{Enabled: p.Core.USSDEnabled(), Answered: v.Answered.Load(), Refused: v.Refused.Load(), Failed: v.Failed.Load()}
	}
	if v := p.Conferences; v != nil {
		c := &v.Counters
		s.Conference = ConferenceStatus{Enabled: true, Active: v.Active(), Created: c.Created.Load(), Refused: c.Refused.Load(),
			Joined: c.Joined.Load(), NotJoined: c.NotJoined.Load()}
	}
	if x := p.XCAP; x != nil {
		c := &x.Counters
		s.XCAP = XCAPStatus{Enabled: true, Listen: p.XCAPListen, Requests: c.Requests.Load(), Changes: c.Changes.Load(),
			Forbidden: c.Forbidden.Load(), NotFound: c.NotFound.Load(), Conflicts: c.Conflicts.Load(),
			Precondition: c.Precondition.Load(), Unsupported: c.Unsupported.Load(), Failed: c.Failed.Load()}
		if g := x.GBA; g != nil {
			s.XCAP.Login, s.XCAP.LoggedIn = true, g.Sessions()
			s.XCAP.Challenges, s.XCAP.BadLogins, s.XCAP.NotOwner = g.Counters.Challenges.Load(), g.Counters.BadLogins.Load(), g.Counters.NotOwner.Load()
		}
	}
	s.Diameter = diameterPeers(p.Diameter)
	return s
}

// Register adds the routes.
func (p TAS) Register(a huma.API) {
	registerSettings(a, p.Settings)
	registerSimservs(a, p)
	registerConferences(a, p)
	registerCharging(a, p)
	huma.Get(a, mgmt.BasePath+"/health", func(context.Context, *struct{}) (*struct{ Body Health }, error) {
		return &struct{ Body Health }{Health{"ok"}}, nil
	})
	huma.Get(a, mgmt.BasePath+"/status", func(context.Context, *struct{}) (*struct{ Body TASStatus }, error) {
		return &struct{ Body TASStatus }{p.status()}, nil
	})
	huma.Get(a, mgmt.BasePath+"/logs", func(context.Context, *struct{}) (*struct{ Body []LogLine }, error) {
		return &struct{ Body []LogLine }{logLines(p.Logs)}, nil
	}, func(o *huma.Operation) { o.Description = "The most recent log records, oldest first." })
}

// Metrics writes Prometheus text.
func (p TAS) Metrics(w io.Writer) {
	s := p.status()
	one := func(name, kind, help, labels string, v any) {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n%s%s %v\n", name, help, name, kind, name, labels, v)
	}
	one("tas_build_info", "gauge", "Build information.", fmt.Sprintf("{version=%q}", s.Version), 1)
	fmt.Fprintf(w, "# HELP tas_sip_messages_total SIP messages parsed.\n# TYPE tas_sip_messages_total counter\n")
	fmt.Fprintf(w, "tas_sip_messages_total{network=\"udp\"} %d\ntas_sip_messages_total{network=\"tcp\"} %d\n", s.SIP.UDPMessages, s.SIP.TCPMessages)
	one("tas_sip_parse_errors_total", "counter", "SIP messages refused.", "", s.SIP.ParseErrors)
	one("tas_sip_tcp_refused_total", "counter", "TCP connections over the limit.", "", s.SIP.TCPRefused)
	one("tas_sip_tcp_open", "gauge", "Open SIP TCP connections.", "", s.SIP.TCPOpen)
	one("tas_requests_total", "counter", "Requests received, ACK not counted.", "", s.Requests)
	one("tas_options_total", "counter", "OPTIONS answered with 200.", "", s.Options)
	one("tas_rejected_total", "counter", "Requests answered here with an error.", "", s.Rejected)
	one("tas_numbering_translated_total", "counter", "Local numbering: Request-URIs translated.", "", s.Numbering.Translated)
	one("tas_numbering_not_translated_total", "counter", "Local numbering: requests passed on unchanged.", "", s.Numbering.NotTranslated)
	one("tas_cdiv_diverted_total", "counter", "Call forwarding: calls forwarded.", "", s.MMTel.Diverted)
	one("tas_cdiv_refused_total", "counter", "Call forwarding: calls refused at the diversion limit.", "", s.MMTel.DivertRefused)
	one("tas_barring_icb_rejected_total", "counter", "Barring: incoming calls barred (603).", "", s.MMTel.ICBRejected)
	one("tas_barring_acr_rejected_total", "counter", "Barring: anonymous incoming calls rejected (433).", "", s.MMTel.ACRRejected)
	one("tas_barring_ocb_rejected_total", "counter", "Barring: outgoing calls and forwarding targets barred (603).", "", s.MMTel.OCBRejected)
	one("tas_cw_calls_waiting_total", "counter", "Communication waiting: ringing answers saying the call is waiting.", "", s.MMTel.CallsWaiting)
	one("tas_cdiv_hss_unavailable_total", "counter", "Call forwarding: calls handled as having no settings because the HSS could not be asked.", "", s.MMTel.HSSUnavailable)
	one("tas_sh_held_users", "gauge", "Users whose settings are held, subscribed to in the HSS.", "", s.MMTel.HeldUsers)
	if a := s.Announcements; a.Enabled {
		one("tas_announcements", "gauge", "Announcements in progress.", "", a.Active)
		one("tas_announcements_stopped_total", "counter", "Announcements that ended early.", "", a.Stopped)
		one("tas_announcements_not_ready_total", "counter", "Announcements given up because the phone was not ready.", "", a.NotReady)
		one("tas_announcements_skipped_total", "counter", "Failed calls with a message that was not played.", "", a.Skipped)
		one("tas_announcements_no_media_total", "counter", "Announcements not played: no free media port.", "", a.NoMedia)
		fmt.Fprintf(w, "# HELP tas_announcements_played_total Announcements played.\n# TYPE tas_announcements_played_total counter\n")
		for _, m := range a.Messages {
			fmt.Fprintf(w, "tas_announcements_played_total{message=%q} %d\n", m.Name, m.Played)
		}
	}
	if u := s.USSD; u.Enabled {
		one("tas_ussd_answered_total", "counter", "USSD: codes answered with their text.", "", u.Answered)
		one("tas_ussd_refused_total", "counter", "USSD: requests refused.", "", u.Refused)
		one("tas_ussd_failed_total", "counter", "USSD: requests that ended before the answer.", "", u.Failed)
	}
	if s.Conference.Enabled {
		one("tas_conferences", "gauge", "Conferences in progress.", "", s.Conference.Active)
		one("tas_conferences_created_total", "counter", "Conferences created.", "", s.Conference.Created)
		one("tas_conference_requests_refused_total", "counter", "Requests to the conference factory or a conference refused.", "", s.Conference.Refused)
		one("tas_conference_parties_joined_total", "counter", "Parties brought into a conference, creators not counted.", "", s.Conference.Joined)
		one("tas_conference_parties_not_joined_total", "counter", "Parties that could not be brought into a conference.", "", s.Conference.NotJoined)
	}
	if c := s.Charging; c.Enabled {
		one("tas_charging_calls", "gauge", "Charging: calls in progress.", "", c.Active)
		one("tas_charging_calls_total", "counter", "Charging: calls the OCS let through.", "", c.Calls)
		one("tas_charging_refused_total", "counter", "Charging: calls refused.", "", c.Refused)
		one("tas_charging_stopped_total", "counter", "Charging: calls ended by the credit or for want of an answer.", "", c.Stopped)
		one("tas_charging_uncharged_total", "counter", "Charging: calls that went on uncharged because no OCS answered.", "", c.Uncharged)
		one("tas_charging_ocs_failures_total", "counter", "Charging: requests no OCS answered.", "", c.OCSFailures)
		if c.LastAnswer != nil {
			one("tas_charging_ocs_last_answer_timestamp_seconds", "gauge", "Charging: when the OCS last answered.", "", c.LastAnswer.Unix())
		}
	}
	if s.XCAP.Enabled {
		x := s.XCAP
		fmt.Fprintf(w, "# HELP tas_xcap_requests_total XCAP requests received.\n# TYPE tas_xcap_requests_total counter\ntas_xcap_requests_total %d\n", x.Requests)
		if x.Login {
			one("tas_xcap_logged_in", "gauge", "XCAP: phones' logins held.", "", x.LoggedIn)
			one("tas_xcap_challenges_total", "counter", "XCAP: phones asked to log in (401).", "", x.Challenges)
			one("tas_xcap_bad_logins_total", "counter", "XCAP: logins that were wrong.", "", x.BadLogins)
			one("tas_xcap_not_owner_total", "counter", "XCAP: requests for another user's settings (409).", "", x.NotOwner)
		}
		one("tas_xcap_changes_total", "counter", "XCAP PUT and DELETE that changed a user's settings.", "", x.Changes)
		fmt.Fprintf(w, "# HELP tas_xcap_errors_total XCAP requests answered with an error, by kind.\n# TYPE tas_xcap_errors_total counter\n")
		for _, e := range []struct {
			kind string
			v    uint64
		}{{"forbidden", x.Forbidden}, {"not_found", x.NotFound}, {"conflict", x.Conflicts},
			{"precondition", x.Precondition}, {"unsupported", x.Unsupported}, {"failed", x.Failed}} {
			fmt.Fprintf(w, "tas_xcap_errors_total{kind=%q} %d\n", e.kind, e.v)
		}
	}
	if len(s.Diameter) > 0 {
		fmt.Fprintf(w, "# HELP tas_diameter_peer_open Whether the connection is open.\n# TYPE tas_diameter_peer_open gauge\n")
		for _, d := range s.Diameter {
			open := 0
			if d.State == diameter.StateOpen.String() {
				open = 1
			}
			fmt.Fprintf(w, "tas_diameter_peer_open{peer=%q} %d\n", d.Name, open)
		}
	}
}
