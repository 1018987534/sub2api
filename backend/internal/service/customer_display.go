package service

import (
	"regexp"
	"strings"
)

// Configurable customer copy describes the product, not its supply chain.
// Source identities also require review against the actual supplier inventory.
var internalSourceText = regexp.MustCompile(`(?i)上游|供应商|供應商|中转商|中轉商|内部账单|內部帳單|账单型号|帳單型號|模型映射|\bupstream\b|\bsuppliers?\b|\bresellers?\b|\bprovider\s+(?:account|billing|endpoint)\b|https?://|(?:[a-z0-9][a-z0-9-]*\.)+[a-z]{2,}(?:\b|/)`)

func hasInternalSourceText(text string) bool { return internalSourceText.MatchString(text) }

// CustomerFacingErrorMessage is applied only at error response writers. Internal
// matching, account protection, billing and diagnostic records retain the source.
func CustomerFacingErrorMessage(message string) string {
	if hasInternalSourceText(message) || strings.Contains(strings.ToLower(message), "upstream") {
		return "The service could not complete this request. Please try again later."
	}
	return message
}
func CustomerFacingErrorType(value string) string {
	if strings.Contains(strings.ToLower(value), "upstream") {
		return "api_error"
	}
	return value
}
func CustomerFacingErrorCode(value string) string {
	if strings.Contains(strings.ToLower(value), "upstream") {
		return "service_error"
	}
	return value
}
