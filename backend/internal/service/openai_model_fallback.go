package service

import (
	"context"
	"strings"
	"time"
)

const DefaultOpenAIModelFallbackModel = "gpt-6.1-sol"
const openAIModelFallbackCacheTTL = 5 * time.Second

type cachedOpenAIModelFallback struct {
	enabled   bool
	model     string
	expiresAt time.Time
}

func normalizeOpenAIModelFallbackModel(model string) string {
	if model = strings.TrimSpace(model); model != "" {
		return model
	}
	return DefaultOpenAIModelFallbackModel
}

func (s *SettingService) GetOpenAIModelFallback(ctx context.Context) (bool, string) {
	if s == nil || s.settingRepo == nil {
		return false, DefaultOpenAIModelFallbackModel
	}
	s.openAIModelFallbackMu.Lock()
	defer s.openAIModelFallbackMu.Unlock()
	if cached := s.openAIModelFallbackCache; cached != nil && time.Now().Before(cached.expiresAt) {
		return cached.enabled, cached.model
	}
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	values, err := s.settingRepo.GetMultiple(readCtx, []string{SettingKeyOpenAIModelFallbackEnabled, SettingKeyOpenAIModelFallbackModel})
	cached := &cachedOpenAIModelFallback{model: DefaultOpenAIModelFallbackModel, expiresAt: time.Now().Add(openAIModelFallbackCacheTTL)}
	if err == nil {
		cached.enabled = values[SettingKeyOpenAIModelFallbackEnabled] == "true"
		cached.model = normalizeOpenAIModelFallbackModel(values[SettingKeyOpenAIModelFallbackModel])
	}
	s.openAIModelFallbackCache = cached
	return cached.enabled, cached.model
}

// ResolveOpenAITextModelMapping adds only a configured-model check to the
// official channel mapping result. It does not retry, write errors, change
// accounts, or inspect upstream responses. The ordinary gateway owns all of
// those steps after it receives the mapped model.
func (s *OpenAIGatewayService) ResolveOpenAITextModelMapping(ctx context.Context, groupID *int64, model, platform string, requireCompact bool) (ChannelMappingResult, bool) {
	mapping, restricted := s.ResolveChannelMappingAndRestrict(ctx, groupID, model)
	mapping, _ = s.ApplyOpenAIModelFallback(ctx, groupID, mapping.MappedModel, platform, requireCompact, mapping)
	return mapping, restricted
}

// Messages dispatch may already have a family mapping. Judge that effective
// routing model, and only replace the official mapping when it is unsupported.
func (s *OpenAIGatewayService) ApplyOpenAIModelFallback(ctx context.Context, groupID *int64, routingModel, platform string, requireCompact bool, mapping ChannelMappingResult) (ChannelMappingResult, bool) {
	if platform != PlatformOpenAI || groupID == nil || strings.TrimSpace(routingModel) == "" || IsGPTImageGenerationModel(routingModel) || openAICompositePoolActive(ctx) {
		return mapping, false
	}
	enabled, fallback := s.settingService.GetOpenAIModelFallback(ctx)
	if !enabled || strings.TrimSpace(routingModel) == fallback {
		return mapping, false
	}
	diagnosis := s.diagnoseModelAvailabilityForPlatform(ctx, groupID, routingModel, PlatformOpenAI, requireCompact)
	if !diagnosis.HasModelSupport {
		mapping.MappedModel = fallback
		mapping.Mapped = true
		return mapping, true
	}
	return mapping, false
}
