package email

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// List-Unsubscribe header names (RFC 2369, RFC 8058).
const (
	HeaderListUnsubscribe     = "List-Unsubscribe"
	HeaderListUnsubscribePost = "List-Unsubscribe-Post"
)

// Unsubscribe methods, in order of preference.
const (
	UnsubscribeOneClick = "one-click" // RFC 8058 HTTPS POST, no user interaction
	UnsubscribeMailto   = "mailto"    // send an email to the list's address
	UnsubscribeWeb      = "web"       // open the sender's page in the browser
)

// UnsubscribeInfo describes how a message can be unsubscribed from.
type UnsubscribeInfo struct {
	Method string `json:"method"` // "" when the message offers no unsubscribe
	URL    string `json:"url"`    // HTTPS URL (one-click) or web URL
	Mailto string `json:"mailto"` // mailto: URI (method mailto)
	Domain string `json:"domain"` // host or mail domain, for display
}

// ParseUnsubscribe reads List-Unsubscribe / List-Unsubscribe-Post from a raw
// header block and picks the best method: one-click HTTPS POST when the
// sender advertises it, else mailto, else a web link.
func ParseUnsubscribe(headerBlock []byte) UnsubscribeInfo {
	hdr, err := textproto.NewReader(bufio.NewReader(bytes.NewReader(append(bytes.TrimRight(headerBlock, "\r\n"), "\r\n\r\n"...)))).ReadMIMEHeader()
	if err != nil && len(hdr) == 0 {
		return UnsubscribeInfo{}
	}

	var httpsURL, webURL, mailto string
	for _, raw := range hdr.Values(HeaderListUnsubscribe) {
		for _, target := range angleTargets(raw) {
			u, err := url.Parse(target)
			if err != nil {
				continue
			}
			switch strings.ToLower(u.Scheme) {
			case "https":
				if httpsURL == "" {
					httpsURL = u.String()
				}
				if webURL == "" {
					webURL = u.String()
				}
			case "http":
				if webURL == "" {
					webURL = u.String()
				}
			case "mailto":
				if mailto == "" && u.Opaque != "" {
					mailto = u.String()
				}
			}
		}
	}

	oneClick := false
	for _, v := range hdr.Values(HeaderListUnsubscribePost) {
		if strings.EqualFold(strings.TrimSpace(v), "List-Unsubscribe=One-Click") {
			oneClick = true
		}
	}

	switch {
	case oneClick && httpsURL != "":
		return UnsubscribeInfo{Method: UnsubscribeOneClick, URL: httpsURL, Domain: hostOf(httpsURL)}
	case mailto != "":
		addr, _, _, _ := ParseMailtoUnsubscribe(mailto)
		domain := addr
		if i := strings.LastIndexByte(addr, '@'); i >= 0 {
			domain = addr[i+1:]
		}
		return UnsubscribeInfo{Method: UnsubscribeMailto, Mailto: mailto, Domain: domain}
	case webURL != "":
		return UnsubscribeInfo{Method: UnsubscribeWeb, URL: webURL, Domain: hostOf(webURL)}
	}
	return UnsubscribeInfo{}
}

// angleTargets extracts the <...> entries of a List-Unsubscribe value.
func angleTargets(v string) []string {
	var out []string
	for {
		i := strings.IndexByte(v, '<')
		if i < 0 {
			return out
		}
		j := strings.IndexByte(v[i:], '>')
		if j < 0 {
			return out
		}
		if t := strings.TrimSpace(v[i+1 : i+j]); t != "" {
			out = append(out, t)
		}
		v = v[i+j+1:]
	}
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// ParseMailtoUnsubscribe splits a mailto: unsubscribe URI into its first
// address, subject and body (defaults: "unsubscribe" for both).
func ParseMailtoUnsubscribe(raw string) (addr, subject, body string, err error) {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "mailto") {
		return "", "", "", fmt.Errorf("not a mailto URI")
	}
	to, _ := url.PathUnescape(u.Opaque)
	addr = strings.TrimSpace(strings.Split(to, ",")[0])
	if addr == "" || !strings.Contains(addr, "@") {
		return "", "", "", fmt.Errorf("mailto URI has no address")
	}
	q := u.Query()
	subject = q.Get("subject")
	if subject == "" {
		subject = "unsubscribe"
	}
	body = q.Get("body")
	if body == "" {
		body = "unsubscribe"
	}
	return addr, subject, body, nil
}

// ErrUnsafeUnsubscribeTarget is returned when a one-click URL resolves to a
// loopback, private or otherwise non-public address.
var ErrUnsafeUnsubscribeTarget = errors.New("unsubscribe URL points to a non-public address")

// PostOneClickUnsubscribe performs the RFC 8058 one-click unsubscribe:
// an HTTPS POST of "List-Unsubscribe=One-Click", without cookies or
// credentials, not following redirects.
//
// The URL comes from the sender, so the request may only reach public
// addresses: a message must not be able to make the client POST into the
// user's local network (router admin pages, intranet services).
func PostOneClickUnsubscribe(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return fmt.Errorf("one-click unsubscribe requires an https URL")
	}

	dialer := &net.Dialer{
		Timeout: 15 * time.Second,
		// Checked on the resolved address actually being dialed, so DNS
		// tricks can't route around it.
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if !isPublicIP(net.ParseIP(host)) {
				return ErrUnsafeUnsubscribeTarget
			}
			return nil
		},
	}
	client := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DialContext:         dialer.DialContext,
			TLSHandshakeTimeout: 15 * time.Second,
			Proxy:               nil, // a proxy would bypass the address check
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader("List-Unsubscribe=One-Click"))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Aerion")

	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, ErrUnsafeUnsubscribeTarget) {
			return ErrUnsafeUnsubscribeTarget
		}
		return fmt.Errorf("unsubscribe request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("unsubscribe request returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() ||
		isCGNAT(ip))
}

// isCGNAT reports 100.64.0.0/10 (carrier-grade NAT, also Tailscale).
func isCGNAT(ip net.IP) bool {
	v4 := ip.To4()
	return v4 != nil && v4[0] == 100 && v4[1]&0xC0 == 64
}
