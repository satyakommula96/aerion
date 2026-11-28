package app

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/hkdb/aerion/internal/account"
	"github.com/hkdb/aerion/internal/email"
	"github.com/hkdb/aerion/internal/logging"
	"github.com/hkdb/aerion/internal/smtp"
)

// ============================================================================
// One-click unsubscribe (List-Unsubscribe, RFC 2369 / RFC 8058)
// ============================================================================

// unsubscribeCache remembers each message's List-Unsubscribe info so the
// viewer can ask on every open without an IMAP round trip each time.
var unsubscribeCache = struct {
	sync.Mutex
	m map[string]email.UnsubscribeInfo
}{m: map[string]email.UnsubscribeInfo{}}

const unsubscribeCacheMax = 500

// GetUnsubscribeInfo reports how the message's sender can be unsubscribed
// from (method "" when it offers no List-Unsubscribe). It fetches only the
// two header fields from the server, once per message.
func (a *App) GetUnsubscribeInfo(messageID string) (*email.UnsubscribeInfo, error) {
	unsubscribeCache.Lock()
	if info, ok := unsubscribeCache.m[messageID]; ok {
		unsubscribeCache.Unlock()
		return &info, nil
	}
	unsubscribeCache.Unlock()

	msg, err := a.messageStore.Get(messageID)
	if err != nil {
		return nil, fmt.Errorf("failed to get message: %w", err)
	}
	if msg == nil {
		return nil, fmt.Errorf("message not found: %s", messageID)
	}

	ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
	defer cancel()
	headers, err := a.syncEngine.FetchHeaderFields(ctx, msg.AccountID, msg.FolderID, msg.UID,
		[]string{email.HeaderListUnsubscribe, email.HeaderListUnsubscribePost})
	if err != nil {
		return nil, fmt.Errorf("failed to fetch headers: %w", err)
	}
	info := email.ParseUnsubscribe(headers)

	unsubscribeCache.Lock()
	if len(unsubscribeCache.m) >= unsubscribeCacheMax {
		unsubscribeCache.m = map[string]email.UnsubscribeInfo{}
	}
	unsubscribeCache.m[messageID] = info
	unsubscribeCache.Unlock()
	return &info, nil
}

// Unsubscribe unsubscribes from the message's sender using the best method
// it offers and returns that method: "one-click" (HTTPS POST, done),
// "mailto" (unsubscribe email sent from the account) or "web" (the sender's
// page opened in the browser for the user to finish). The frontend confirms
// with the user before calling this.
func (a *App) Unsubscribe(messageID string) (string, error) {
	log := logging.WithComponent("app.unsubscribe")

	info, err := a.GetUnsubscribeInfo(messageID)
	if err != nil {
		return "", err
	}

	switch info.Method {
	case email.UnsubscribeOneClick:
		ctx, cancel := context.WithTimeout(a.ctx, 45*time.Second)
		defer cancel()
		if err := email.PostOneClickUnsubscribe(ctx, info.URL); err != nil {
			log.Warn().Err(err).Str("domain", info.Domain).Msg("One-click unsubscribe failed")
			return "", err
		}
	case email.UnsubscribeMailto:
		if err := a.sendUnsubscribeEmail(messageID, info.Mailto); err != nil {
			log.Warn().Err(err).Str("domain", info.Domain).Msg("Unsubscribe email failed")
			return "", err
		}
	case email.UnsubscribeWeb:
		if err := a.OpenURL(info.URL); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("this message has no unsubscribe option")
	}

	log.Info().Str("method", info.Method).Str("domain", info.Domain).Msg("Unsubscribed")
	return info.Method, nil
}

// sendUnsubscribeEmail sends the mailto: unsubscribe request from the
// identity the message was addressed to (as a reply would).
func (a *App) sendUnsubscribeEmail(messageID, mailto string) error {
	addr, subject, body, err := email.ParseMailtoUnsubscribe(mailto)
	if err != nil {
		return err
	}
	msg, err := a.messageStore.Get(messageID)
	if err != nil || msg == nil {
		return fmt.Errorf("message not found: %s", messageID)
	}

	identities, err := a.accountStore.GetIdentities(msg.AccountID)
	if err != nil {
		return fmt.Errorf("failed to get identities: %w", err)
	}
	from := selectReplyFromIdentity(identities, msg)
	if from == nil {
		acc, _ := a.accountStore.Get(msg.AccountID)
		if acc == nil {
			return fmt.Errorf("account not found: %s", msg.AccountID)
		}
		from = &account.Identity{Email: acc.Email, Name: acc.Name}
	}

	out := smtp.ComposeMessage{
		From:     smtp.Address{Name: from.Name, Address: from.Email},
		To:       []smtp.Address{{Address: addr}},
		Subject:  subject,
		TextBody: body,
	}
	if _, err := a.composeOps.sendMessage(a.ctx, msg.AccountID, out, nil); err != nil {
		return fmt.Errorf("failed to send unsubscribe email: %w", err)
	}
	return nil
}
