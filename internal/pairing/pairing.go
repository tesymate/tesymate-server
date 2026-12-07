// Package pairing builds the link a phone opens to connect to this server.
//
// Format: tesymate://connect?url=<public server URL>&key=<API key>
// The key travels only from the terminal (QR code) to the phone's camera and
// then into the app; it never passes through a third-party service.
package pairing

import (
	"errors"
	"io"
	"net/url"
	"strings"

	"github.com/mdp/qrterminal/v3"
)

const Scheme = "tesymate"

var ErrBadURL = errors.New("public URL must start with http:// or https://")

// Link returns the pairing deep link for a server URL and an API key.
func Link(publicURL, key string) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(publicURL), "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", ErrBadURL
	}
	q := url.Values{}
	q.Set("url", u.String())
	q.Set("key", key)
	return Scheme + "://connect?" + q.Encode(), nil
}

// WriteQR renders the link as a terminal QR code (half blocks keep it small).
func WriteQR(w io.Writer, link string) {
	qrterminal.GenerateWithConfig(link, qrterminal.Config{
		Level:          qrterminal.L,
		Writer:         w,
		HalfBlocks:     true,
		BlackChar:      qrterminal.BLACK_BLACK,
		WhiteBlackChar: qrterminal.WHITE_BLACK,
		WhiteChar:      qrterminal.WHITE_WHITE,
		BlackWhiteChar: qrterminal.BLACK_WHITE,
		QuietZone:      2,
	})
}
