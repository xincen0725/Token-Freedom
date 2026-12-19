package bridge

import (
	"encoding/base64"
	"net/url"
)

// uri is a thin wrapper over a parsed share-link URL with the legacy
// urlsplit-shaped accessors.
type uri struct {
	u *url.URL
}

func parseURI(text string) (*uri, error) {
	u, err := url.Parse(text)
	if err != nil {
		return nil, err
	}
	return &uri{u: u}, nil
}

func (w *uri) Scheme() string      { return w.u.Scheme }
func (w *uri) Hostname() string    { return w.u.Hostname() }
func (w *uri) Port() string        { return w.u.Port() }
func (w *uri) Path() string        { return w.u.Path }
func (w *uri) Host() string        { return w.u.Host }
func (w *uri) User() *url.Userinfo { return w.u.User }

func unescape(text string) (string, error) { return url.QueryUnescape(text) }

func base64Decode(padded string) ([]byte, error) {
	for _, decoder := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		if raw, err := decoder.DecodeString(padded); err == nil {
			return raw, nil
		}
	}
	return base64.StdEncoding.DecodeString(padded)
}
