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
	// Diameter is the connections to the HSS (Sh); empty when mmtel is off.
	Diameter []DiameterPeer `json:"diameter" nullable:"false"`
}

// DiameterPeer is one Diameter connection.
type DiameterPeer struct {
	Name      string `json:"name"`
	Transport string `json:"transport"`
	State     string `json:"state"`
	Remote    string `json:"remote"`
}

// MMTelStatus is the MMTel module (call forwarding, TS 24.604).
type MMTelStatus struct {
	Enabled        bool   `json:"enabled"`
	Diverted       uint64 `json:"diverted" doc:"Calls forwarded."`
	DivertRefused  uint64 `json:"divert_refused" doc:"Calls refused at the diversion limit."`
	HSSUnavailable uint64 `json:"hss_unavailable" doc:"Calls handled as having no settings because the HSS could not be asked."`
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
	Diameter           *diameter.Pool  // nil when mmtel is off
	Logs               *logs.Ring      // nil: no records shown
	Settings           *config.Manager // nil: GET and PUT /settings answer 503
}

func (p TAS) status() TASStatus {
	s := TASStatus{Role: "tas", Version: p.Version, BuildDate: p.BuildDate, StartedAt: p.StartedAt, Diameter: []DiameterPeer{}}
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
			HSSUnavailable: c.HSSUnavailable.Load()}
		if st := p.Core.Store(); st != nil {
			s.MMTel.HeldUsers = st.Held()
		}
		if vm, ok := p.Core.Voicemail(); ok {
			s.MMTel.Voicemail, s.MMTel.VoicemailDefaults = vm.URI, vm.Defaults
		}
	}
	if p.Diameter != nil {
		for _, d := range p.Diameter.Status() {
			s.Diameter = append(s.Diameter, DiameterPeer{d.Name, d.Transport, d.State, d.RemoteFQDN})
		}
	}
	return s
}

// Register adds the routes.
func (p TAS) Register(a huma.API) {
	registerSettings(a, p.Settings)
	registerSimservs(a, p)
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
	one("tas_cdiv_hss_unavailable_total", "counter", "Call forwarding: calls handled as having no settings because the HSS could not be asked.", "", s.MMTel.HSSUnavailable)
	one("tas_sh_held_users", "gauge", "Users whose settings are held, subscribed to in the HSS.", "", s.MMTel.HeldUsers)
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
