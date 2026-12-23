package service

import (
	"bytes"
	"encoding/json"
	"errors"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func groupDisablesImageGeneration(c *gin.Context) bool {
	return c != nil && !GroupAllowsImageGeneration(apiKeyGroup(getAPIKeyFromContext(c)))
}

// A client may advertise the built-in generator as a function rather than a
// namespace. Remove only those known aliases for groups without permission.
func stripDisabledGroupImageTools(body []byte) ([]byte, error) {
	if !gjson.ValidBytes(body) {
		return nil, errors.New("invalid request body")
	}
	if !bytes.Contains(body, imageGenLiteralBytes) && !bytes.Contains(body, jsonUnicodeEscapeBytes) {
		return body, nil
	}
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	changed := stripOpenAIImageToolsMatching(root, func(tool map[string]any) bool {
		nested, _ := tool["function"].(map[string]any)
		return isOpenAIImageGenerationToolMap(tool) || (tool["type"] == "function" && (isImageGenFunction(tool) || isImageGenFunction(nested)))
	})
	if !changed {
		return body, nil
	}
	return json.Marshal(root)
}

func isImageGenFunction(tool map[string]any) bool {
	ns, _ := tool["namespace"].(string)
	name, _ := tool["name"].(string)
	return isOpenAIImageGenFunctionReference(ns, name)
}

// The handshake only validates the initial request. Apply the same rule to
// every turn and to tools declared on the connection itself.
func enforceDisabledImageWSRequest(body []byte, model string) ([]byte, error) {
	if IsExplicitImageGenerationIntent(openAIResponsesEndpoint, model, body) {
		return nil, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, ImageGenerationPermissionMessage(), nil)
	}
	out, err := stripDisabledGroupImageTools(body)
	if err != nil {
		return nil, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", err)
	}
	if session := gjson.GetBytes(out, "session"); session.IsObject() && gjson.GetBytes(out, "type").String() == "session.update" {
		if IsExplicitImageGenerationIntent(openAIResponsesEndpoint, "", []byte(session.Raw)) {
			return nil, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, ImageGenerationPermissionMessage(), nil)
		}
		filtered, stripErr := stripDisabledGroupImageTools([]byte(session.Raw))
		if stripErr == nil && !bytes.Equal(filtered, []byte(session.Raw)) {
			out, stripErr = sjson.SetRawBytes(out, "session", filtered)
		}
		if stripErr != nil {
			return nil, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket session", stripErr)
		}
	}
	return out, nil
}
