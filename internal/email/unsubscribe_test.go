package email

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseUnsubscribe(t *testing.T) {
	cases := []struct {
		name, headers, method, domain string
	}{
		{"one-click preferred",
			"List-Unsubscribe: <mailto:u@list.example.com?subject=stop>, <https://news.example.com/u/abc>\r\nList-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n",
			UnsubscribeOneClick, "news.example.com"},
		{"mailto without post header",
			"List-Unsubscribe: <https://news.example.com/u/abc>, <mailto:u@list.example.com>\r\n",
			UnsubscribeMailto, "list.example.com"},
		{"web only",
			"List-Unsubscribe: <http://news.example.com/u/abc>\r\n",
			UnsubscribeWeb, "news.example.com"},
		{"folded header",
			"List-Unsubscribe: <mailto:u@list.example.com>,\r\n <https://news.example.com/u>\r\nList-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n",
			UnsubscribeOneClick, "news.example.com"},
		{"post header but no https: mailto",
			"List-Unsubscribe: <mailto:u@list.example.com>\r\nList-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n",
			UnsubscribeMailto, "list.example.com"},
		{"none", "", "", ""},
		{"garbage", "List-Unsubscribe: nothing useful\r\n", "", ""},
	}
	for _, c := range cases {
		got := ParseUnsubscribe([]byte(c.headers))
		if got.Method != c.method || got.Domain != c.domain {
			t.Errorf("%s: got %+v, want method=%q domain=%q", c.name, got, c.method, c.domain)
		}
	}
}

func TestParseMailtoUnsubscribe(t *testing.T) {
	addr, subj, body, err := ParseMailtoUnsubscribe("mailto:list+unsub@example.com?subject=Remove%20me")
	if err != nil || addr != "list+unsub@example.com" || subj != "Remove me" || body != "unsubscribe" {
		t.Fatalf("got %q %q %q %v", addr, subj, body, err)
	}
	if _, _, _, err := ParseMailtoUnsubscribe("mailto:?subject=x"); err == nil {
		t.Fatal("accepted mailto with no address")
	}
}

func TestIsPublicIP(t *testing.T) {
	for ip, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true,
		"127.0.0.1": false, "::1": false, "10.1.2.3": false, "192.168.1.1": false,
		"172.16.0.5": false, "169.254.169.254": false, "100.100.1.1": false,
		"0.0.0.0": false, "fe80::1": false, "fd00::1": false,
	} {
		if got := isPublicIP(net.ParseIP(ip)); got != want {
			t.Errorf("isPublicIP(%s) = %v, want %v", ip, got, want)
		}
	}
}

// A sender-supplied URL must not be able to reach the local machine or LAN.
func TestPostOneClickRefusesLocalTargets(t *testing.T) {
	hit := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer srv.Close()

	err := PostOneClickUnsubscribe(context.Background(), srv.URL+"/unsub")
	if !errors.Is(err, ErrUnsafeUnsubscribeTarget) {
		t.Fatalf("err = %v, want ErrUnsafeUnsubscribeTarget", err)
	}
	if hit {
		t.Fatal("request reached a loopback server")
	}
}

func TestPostOneClickRequiresHTTPS(t *testing.T) {
	if err := PostOneClickUnsubscribe(context.Background(), "http://example.com/u"); err == nil {
		t.Fatal("accepted a plain http URL")
	}
}
