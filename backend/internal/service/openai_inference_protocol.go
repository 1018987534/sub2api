package service

import "strings"

func inferenceProtocol(account *Account, requested string) string {
	if shouldForwardOpenAIResponsesViaRawChatCompletions(account) {
		return "chat_completions"
	}
	if account != nil && account.GetExtraString("openai_responses_mode") == "force_responses" {
		return "responses"
	}
	if strings.Contains(strings.ToLower(requested), "chat") {
		return "chat_completions"
	}
	if strings.Contains(strings.ToLower(requested), "messages") {
		return "messages"
	}
	return "responses"
}
