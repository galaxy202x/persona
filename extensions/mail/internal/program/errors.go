package program

import (
	"fmt"
	"math"
	"net/http"

	portable "github.com/nwverse/persona-extensions/extensions/mail/internal/mail"
	"github.com/nwverse/persona-extensions/extensions/mail/internal/program/internal/i18n"
)

var (
	ErrMessageTooLarge         = portable.ErrMessageTooLarge
	ErrUIDValidityChanged      = portable.ErrUIDValidityChanged
	ErrUnexpectedFetchResponse = portable.ErrUnexpectedFetchResponse
)

type (
	MessageTooLargeError = portable.MessageTooLargeError
	UIDValidityError     = portable.UIDValidityError
)

// UnknownAccountError names an account that is no longer connected to this manager. It keeps the expected
// failure's code, status and localized summary when a caller exposes it through another API, such as translation.
type UnknownAccountError struct {
	account string
}

func (e *UnknownAccountError) Error() string { return e.Text(i18n.En) }

// Text is the account-specific explanation in the client's language.
func (e *UnknownAccountError) Text(l i18n.Lang) string {
	return i18n.T(l, "mail-errors.account_unknown", i18n.Args{"account": e.account})
}

func (*UnknownAccountError) Code() string    { return "mail_account_unknown" }
func (*UnknownAccountError) HTTPStatus() int { return http.StatusNotFound }

// IncompleteSearchError means at least one account could not be read in an all-account search or inbox listing.
// It deliberately excludes upstream details, which can contain credentials or account identifiers.
type IncompleteSearchError struct{}

func (*IncompleteSearchError) Error() string { return i18n.T(i18n.En, "mail-errors.search_incomplete") }

// Text describes the incomplete result in the client's language.
func (*IncompleteSearchError) Text(l i18n.Lang) string {
	return i18n.T(l, "mail-errors.search_incomplete")
}

func (*IncompleteSearchError) Code() string    { return "mail_search_incomplete" }
func (*IncompleteSearchError) HTTPStatus() int { return http.StatusBadGateway }

// UnreachableError is an account whose server could not be reached, or whose connection ended under the operation,
// on the first try and again on the one reconnect (withConnAt). It says so in words; the raw error is in the log and
// stays in its chain for errors.Is / errors.As.
type UnreachableError struct {
	account string
	err     error
}

func (e *UnreachableError) Error() string { return e.Text(i18n.En) }

// Text says it in the client's language.
func (*UnreachableError) Text(l i18n.Lang) string { return i18n.T(l, "mail-errors.unreachable") }

func (e *UnreachableError) Unwrap() error { return e.err }
func (*UnreachableError) Code() string    { return "mail_unreachable" }
func (*UnreachableError) HTTPStatus() int { return http.StatusBadGateway }

type localizedMessageTooLarge struct {
	err *MessageTooLargeError
}

func (e localizedMessageTooLarge) Error() string { return e.Text(i18n.En) }

func (e localizedMessageTooLarge) Text(l i18n.Lang) string {
	limit := e.err.Limit
	if limit <= 0 {
		limit = portable.MaxMessageBytes
	}
	if e.err.Size > 0 {
		return i18n.T(l, "mail-errors.message_too_large_sized", i18n.Args{
			"size":  formatByteSize(e.err.Size),
			"limit": formatByteSize(limit),
		})
	}
	return i18n.T(l, "mail-errors.message_too_large", i18n.Args{
		"limit": formatByteSize(limit),
	})
}

func (e localizedMessageTooLarge) Unwrap() error { return e.err }

type localizedAttachmentTooLarge struct {
	err error
}

func (e localizedAttachmentTooLarge) Error() string { return e.Text(i18n.En) }

func (e localizedAttachmentTooLarge) Text(l i18n.Lang) string {
	return i18n.T(l, "mail-errors.attachment_too_large")
}

func (e localizedAttachmentTooLarge) Unwrap() error { return e.err }

func formatByteSize(n int64) string {
	if n < 0 {
		n = 0
	}
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<20:
		tenths := math.Ceil(float64(n) / (1 << 20) * 10)
		return fmt.Sprintf("%.1f MiB", tenths/10)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", n>>10)
	case n >= 1<<10:
		tenths := math.Ceil(float64(n) / (1 << 10) * 10)
		return fmt.Sprintf("%.1f KiB", tenths/10)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
