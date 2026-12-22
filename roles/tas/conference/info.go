package conference

import (
	"encoding/xml"
	"slices"
	"strconv"
	"time"

	"vectorcore-tas/internal/ua"
)

// The conference event package (RFC 4575), with the elements that IR.92 §2.3.3
// asks for at least.
const (
	eventPackage    = "conference"
	infoType        = "application/conference-info+xml"
	infoNamespace   = "urn:ietf:params:xml:ns:conference-info"
	infoLasts       = time.Hour // RFC 4575 §3.3: the default expiration
	xmlDeclaration  = `<?xml version="1.0" encoding="UTF-8"?>` + "\n"
	anonymousPrefix = "Anonymous"
)

// watcher is one subscription to the conference's state.
type watcher struct {
	c       *Conference
	p       *party // the subscriber
	sub     *ua.Subscription
	version uint32
}

func (w *watcher) options() ua.SubscriptionOptions {
	return ua.SubscriptionOptions{Expires: infoLasts,
		Refreshed: func(s *ua.Subscription) { w.sub = s; w.tell() },
		Ended:     func(*ua.Subscription, string) { w.gone() }}
}

func (w *watcher) gone() {
	w.c.subs = slices.DeleteFunc(w.c.subs, func(o *watcher) bool { return o == w })
}

func (w *watcher) tell() {
	if w.sub != nil {
		w.version++
		w.sub.Notify(infoType, w.c.document(w.p, w.version))
	}
}

type infoDoc struct {
	XMLName     xml.Name `xml:"conference-info"`
	NS          string   `xml:"xmlns,attr"`
	Entity      string   `xml:"entity,attr"`
	State       string   `xml:"state,attr"`
	Version     uint32   `xml:"version,attr"`
	Description struct {
		Max int `xml:"maximum-user-count"`
	} `xml:"conference-description"`
	Users struct {
		User []infoUser `xml:"user"`
	} `xml:"users"`
}

type infoUser struct {
	Entity   string `xml:"entity,attr"`
	State    string `xml:"state,attr"`
	Display  string `xml:"display-text"`
	Endpoint struct {
		Entity string `xml:"entity,attr"`
		Status string `xml:"status"`
	} `xml:"endpoint"`
}

// document is the whole state for one subscriber (state "full", RFC 4575 §4.4).
// Parties that restrict their identity are not named to others (TS 24.605
// §4.6.3, §4.6.5) but as RFC 4575 §5.6 shows for anonymous users.
func (c *Conference) document(to *party, version uint32) []byte {
	d := infoDoc{NS: infoNamespace, Entity: c.uri, State: "full", Version: version}
	d.Description.Max = c.s.set.MaxParties
	for _, p := range c.parties {
		u := infoUser{Entity: p.who.uri, State: "full", Display: p.who.name}
		if p.who.hidden && p != to {
			n := strconv.Itoa(p.n)
			u.Entity, u.Display = "sip:anonymous"+n+"@anonymous.invalid", anonymousPrefix+n
		}
		if u.Display == "" {
			u.Display = u.Entity // IR.92 §2.3.3
		}
		u.Endpoint.Entity, u.Endpoint.Status = u.Entity, p.status
		d.Users.User = append(d.Users.User, u)
	}
	b, err := xml.Marshal(d)
	if err != nil {
		c.log.Error("conference: no document", "err", err)
		return nil
	}
	return append([]byte(xmlDeclaration), b...)
}
