package diameter

import "vectorcore-tas/internal/diameter/codec"

// ByApplication returns a handler that gives each request to the handler of
// its Application-Id, for a peer that carries several applications. A request
// of another application gets nil (the peer then answers
// DIAMETER_UNABLE_TO_COMPLY).
func ByApplication(apps map[uint32]RequestHandler) RequestHandler {
	return func(req *codec.Message) *codec.Message {
		if h := apps[req.Header.AppID]; h != nil {
			return h(req)
		}
		return nil
	}
}
