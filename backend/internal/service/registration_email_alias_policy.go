package service

import (
	"context"
	"net/mail"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var ErrEmailAliasNotAllowed = infraerrors.BadRequest(
	"EMAIL_ALIAS_NOT_ALLOWED",
	"email aliases and forwarding addresses are not allowed for registration; please use your primary email address",
)

// Only dedicated, publicly documented masking domains belong here. Do not block
// icloud.com, outlook.com or other shared mailbox domains: a random alias on such
// a domain cannot reliably be distinguished from a primary address.
// Sources: Apple Hide My Email, Mozilla Relay, DuckDuckGo Email Protection and
// SimpleLogin's public documentation. Custom-domain forwarding remains unknown.
var registrationEmailMaskDomains = []string{
	"privaterelay.appleid.com",
	"private.icloud.com",
	"mozmail.com",
	"relay.firefox.com",
	"duck.com",
	"simplelogin.com",
	"aleeas.com",
}

func isExplicitRegistrationEmailAlias(email string) bool {
	// OAuth providers are not all constrained by the HTTP form's email validator.
	// Inspect the actual mailbox even if a provider supplies a display-name form.
	if address, err := mail.ParseAddress(strings.TrimSpace(email)); err == nil {
		email = address.Address
	}
	local, domain, ok := splitEmailForAliasDedup(email)
	if !ok {
		return false // Syntax validation remains the caller's responsibility.
	}
	// Reject tagged addresses as an input policy, without assuming that every
	// provider delivers plus addressing to the same inbox.
	if strings.Contains(local, "+") || strings.HasSuffix(strings.TrimSpace(email), ".") {
		return true
	}
	for _, maskedDomain := range registrationEmailMaskDomains {
		if domain == maskedDomain || strings.HasSuffix(domain, "."+maskedDomain) {
			return true
		}
	}
	// A dotted Gmail address may itself be the user's primary address. Preserve
	// it, but retain the existing Gmail/Googlemail canonical-inbox deduplication.
	return false
}

// validateRegistrationEmailAddress applies only to signup/send-signup-code
// paths. Login and password recovery must keep working for historical accounts.
func (s *AuthService) validateRegistrationEmailAddress(ctx context.Context, email string) error {
	if s != nil && s.settingService != nil && s.settingService.IsRegistrationEmailBlacklisted(ctx, email) {
		return ErrEmailBlocked
	}
	if isExplicitRegistrationEmailAlias(email) {
		return ErrEmailAliasNotAllowed
	}
	return nil
}

// Existing OAuth accounts are looked up before this check. A new OAuth identity
// must not turn an alternate spelling of an existing inbox into another account.
func (s *AuthService) validateNewOAuthRegistrationEmail(ctx context.Context, email string) error {
	if err := s.validateRegistrationEmailAddress(ctx, email); err != nil {
		return err
	}
	if s == nil || s.userRepo == nil {
		return ErrServiceUnavailable
	}
	exists, err := s.userRepo.ExistsByEmailAlias(ctx, email)
	if err != nil {
		return ErrServiceUnavailable
	}
	if exists {
		return ErrEmailExists
	}
	return nil
}
