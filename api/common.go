// Package api holds the huma handlers.
package api

import (
	"time"

	"vectorcore-tas/internal/diameter"
	"vectorcore-tas/internal/logs"
)

// Health is the liveness answer.
type Health struct {
	Status string `json:"status" example:"ok"`
}

// SIPCounters are totals since start.
type SIPCounters struct {
	UDPMessages uint64 `json:"udp_messages"`
	TCPMessages uint64 `json:"tcp_messages"`
	ParseErrors uint64 `json:"parse_errors"`
	TCPRefused  uint64 `json:"tcp_refused"`
	TCPOpen     int64  `json:"tcp_open"`
}

// LogLine is one log record.
type LogLine struct {
	Time    time.Time  `json:"time"`
	Level   string     `json:"level" doc:"DEBUG, INFO, WARN or ERROR."`
	Message string     `json:"message"`
	Fields  []LogField `json:"fields" nullable:"false"`
}

// LogField is one detail of a log record, in the order it was logged.
type LogField struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// logLines returns the recent records of r; none when r is nil.
func logLines(r *logs.Ring) []LogLine {
	out := []LogLine{}
	if r == nil {
		return out
	}
	for _, e := range r.Recent() {
		l := LogLine{Time: e.Time, Level: e.Level.String(), Message: e.Message, Fields: []LogField{}}
		for _, f := range e.Fields {
			l.Fields = append(l.Fields, LogField{f.Key, f.Value})
		}
		out = append(out, l)
	}
	return out
}

// DiameterPeer is one Diameter connection.
type DiameterPeer struct {
	Name      string `json:"name"`
	Transport string `json:"transport"`
	State     string `json:"state"`
	Remote    string `json:"remote"`
}

// diameterPeers returns the connections of p; none when p is nil.
func diameterPeers(p *diameter.Pool) []DiameterPeer {
	out := []DiameterPeer{}
	if p != nil {
		for _, d := range p.Status() {
			out = append(out, DiameterPeer{d.Name, d.Transport, d.State, d.RemoteFQDN})
		}
	}
	return out
}
