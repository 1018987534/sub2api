package intelligence

import (
	"context"
	_ "embed"
	"encoding/json"
	"math"
	"strings"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

const dubiasRevision = "9db0f219503bbad738f98d26624992486e47108a"
const dubiasDataSHA = "fcb574e118f6ed1a5d60594284125d9fa9c69ff1dc286b7b94fd7bf162646fd2"
const dubiasDataURL = "https://raw.githubusercontent.com/Ikaleio/dubias/" + dubiasRevision + "/data/shared_detector.bin"

//go:embed dubias_bank.json
var dubiasBank []byte

// Never infer aliases from remote names. A future bank can split a class:
// exact IDs then take precedence, including for an already running round.
const mergedDubiasID = "gpt-6-astra"
const mergedDubiasName = "gpt-6-astra/6.1-sol"
const mergedDubiasAlias = "gpt-6.1-sol"

func dubiasReferenceModel(model string, results []lmfpd.AnalysisResult) string {
	model = strings.TrimSpace(model)
	if model != mergedDubiasAlias {
		return model
	}
	for _, item := range results {
		if item.Model == mergedDubiasAlias {
			return mergedDubiasAlias
		}
		// Older saved analyses may omit labels. Live banks require non-empty labels.
		if item.Model == mergedDubiasID && (item.DisplayName == mergedDubiasName || item.DisplayName == "") {
			model = mergedDubiasID
		}
	}
	return model
}

// Internal model coverage follows the active scorer. Public labels are still
// taken solely from the reviewed, embedded list in public_detail.go.
func DubiasModels() []string {
	bank := pinnedDubiasBank
	if active := liveDubias.active.Load(); active != nil {
		bank = active.bank
	}
	return bank.ids()
}

// DubiasRetry describes a failed HTTP attempt that led to another request for
// the same challenge. Only the final attempt contributes an answer or verdict.
type DubiasRetry struct {
	ErrorCode   string `json:"error_code,omitempty"`
	LimitReason string `json:"limit_reason,omitempty"`
	HTTPStatus  int    `json:"http_status,omitempty"`
	RequestID   string `json:"request_id,omitempty"`
	DelayMS     int64  `json:"delay_ms"`
}

const maxStoredAnswerBytes = 64 << 10

type DubiasSample struct {
	StopReason    string        `json:"stop_reason,omitempty"`
	LimitReason   string        `json:"limit_reason,omitempty"`
	AccountID     int64         `json:"account_id,omitempty"`
	AccountName   string        `json:"account_name,omitempty"` // Populated only for administrator history.
	Prompt        string        `json:"prompt"`
	Answer        string        `json:"answer"`
	AnswerOmitted bool          `json:"answer_omitted,omitempty"`
	ExpectedCount int           `json:"expected_count"`
	RequestID     string        `json:"request_id,omitempty"`
	ErrorCode     string        `json:"error_code,omitempty"`
	HTTPStatus    int           `json:"http_status,omitempty"`
	Retries       []DubiasRetry `json:"retries,omitempty"`
	// The SDK clears short sequences before compiling its diagnostics. Keep
	// the original parse count separately without changing the SDK analysis.
	ObservedNumbers int `json:"observed_numbers,omitempty"`
}

// DubiasSelection contains only aggregate administrator diagnostics.
type DubiasSelection struct {
	Reason              string `json:"reason,omitempty"`
	Audience            string `json:"audience,omitempty"`
	Skipped             int    `json:"skipped,omitempty"`
	Source              string `json:"source"`
	Sessions            int    `json:"sessions,omitempty"`
	Successes           int    `json:"successes,omitempty"`
	ActiveUsers         int    `json:"active_users,omitempty"`
	ActiveConversations int    `json:"active_conversations,omitempty"`
	RecentSuccesses     int    `json:"recent_successful_requests,omitempty"`
	ActivityRank        int    `json:"activity_rank,omitempty"`
	RotationPosition    int    `json:"rotation_position,omitempty"`
	RotationSize        int    `json:"rotation_size,omitempty"`
}

type DubiasResult struct {
	SampleCount   int              `json:"sample_count,omitempty"`
	Selection     *DubiasSelection `json:"selection,omitempty"`
	Detector      string           `json:"detector"`
	SDKRevision   string           `json:"sdk_revision"`
	DataSHA256    string           `json:"data_sha256"`
	BuiltAt       string           `json:"built_at"`
	ExpectedModel string           `json:"expected_model"`
	Reason        string           `json:"reason"`
	Threshold     float64          `json:"threshold,omitempty"`
	Margin        float64          `json:"minimum_margin,omitempty"`
	Samples       []DubiasSample   `json:"samples"`
	Analysis      *lmfpd.Analysis  `json:"analysis,omitempty"`
}

type DubiasScorer interface {
	Analyze([]lmfpd.Output, bool) (*lmfpd.Analysis, error)
	BuiltAt() string
}
type DubiasLoader func(context.Context) (DubiasScorer, error)

// Take exactly one immutable snapshot for the entire round, including recovery.
func LoadDubias(ctx context.Context) (DubiasScorer, error) {
	return liveDubias.load(ctx)
}

// SampleCall must preserve the selected group (or fixed recovery account).
// Each challenge contributes one sample. Only the fixed-account adapter can retry a request.
type SampleCall func(context.Context, Config, *Record) (string, error)

func RunDubias(parent context.Context, c Config, call SampleCall, loader DubiasLoader) Record {
	return RunSelectedDubias(parent, c, call, loader, nil)
}

func RunSelectedDubias(parent context.Context, c Config, call SampleCall, loader DubiasLoader, selection *DubiasSelection) Record {
	start := time.Now()
	r := Record{GroupID: c.GroupID, CheckedAt: start.UTC(), Status: "error"}
	c = c.ForExecution()
	result := &DubiasResult{Selection: selection, Detector: DetectorDubias, SDKRevision: dubiasRevision,
		ExpectedModel: c.Model, SampleCount: 1, Samples: []DubiasSample{}}
	ctx, cancel := context.WithTimeout(parent, time.Duration(c.TimeoutSeconds)*time.Second)
	defer cancel()
	finish := func(reason string) Record {
		result.Reason = reason
		r.Fingerprint = result
		raw, _ := json.Marshal(result)
		r.Answer = string(raw)
		r.DurationMS = time.Since(start).Milliseconds()
		if r.Status == "error" {
			r.Error = reason
		}
		return r
	}
	if loader == nil {
		loader = LoadDubias
	}
	d, err := loader(ctx)
	if err != nil {
		return finish("reference_unavailable")
	}
	result.BuiltAt = d.BuiltAt()
	if ref, ok := d.(*dubiasSnapshot); ok {
		result.DataSHA256 = ref.sha
	}
	challenges, err := lmfpd.GenerateChallenges(1)
	if err != nil {
		return finish("challenge_failed")
	}
	outputs := make([]lmfpd.Output, 0, 1)
	var interrupted string
	for _, challenge := range challenges {
		if ctx.Err() != nil {
			break
		}
		sampleConfig := c
		sampleConfig.Prompt = challenge.Prompt
		sampleRecord := Record{}
		answer, err := call(ctx, sampleConfig, &sampleRecord)
		if err == nil && strings.TrimSpace(answer) == "" {
			err = &SampleError{Code: "response_invalid"}
		}
		sample := DubiasSample{
			Prompt: challenge.Prompt, ExpectedCount: challenge.ExpectedCount,
			StopReason: sampleRecord.SampleStopReason, LimitReason: sampleRecord.SampleLimitReason, RequestID: sampleRecord.RequestID, AccountID: sampleRecord.AccountID, Retries: sampleRecord.SampleRetries,
		}
		if err != nil {
			sample.ErrorCode, sample.HTTPStatus = sampleFailureDiagnostic(ctx, err)
			result.Samples = append(result.Samples, sample)
			interrupted = "sample_failed"
			break
		}
		// The history storage limit must not truncate what the detector sees.
		if len(answer) > maxStoredAnswerBytes {
			sample.AnswerOmitted = true
		} else {
			sample.Answer = answer
		}
		result.Samples = append(result.Samples, sample)
		outputs = append(outputs, lmfpd.Output{Text: answer, ExpectedCount: challenge.ExpectedCount})
	}
	if interrupted == "" && ctx.Err() != nil {
		interrupted = "cancelled_or_timeout"
	}
	if len(outputs) == 0 {
		return finish(interrupted)
	}
	// Send every completed reply verbatim, including letters and mixed text.
	// A later failure must not discard earlier diagnostics or allow a verdict.
	a, err := d.Analyze(outputs, false)
	if err == nil && a != nil && (interrupted == "" || a.Decision == "unscorable") {
		result.Analysis = a
		for _, diag := range a.Diagnostics {
			if !diag.Accepted && diag.ParsedNumbers == 0 && diag.Index >= 0 && diag.Index < len(outputs) {
				result.Samples[diag.Index].ObservedNumbers = len(lmfpd.ParseNumbers(outputs[diag.Index].Text))
			}
		}
	}
	if interrupted != "" {
		return finish(interrupted)
	}
	if result.Analysis == nil || len(outputs) != 1 {
		return finish("analysis_failed")
	}
	r.Status, result.Reason = DubiasSingleSampleVerdict(c.Model, a)
	return finish(result.Reason)
}

// DubiasSingleSampleVerdict uses the SDK's uncalibrated ranking, not a
// three-sample probability. One completed but unscorable answer retains the
// existing internal protection policy; transport failures are handled earlier.
func DubiasSingleSampleVerdict(expected string, a *lmfpd.Analysis) (string, string) {
	if a != nil && len(a.Diagnostics) == 1 {
		switch a.Decision {
		case "unscorable":
			return "degraded", "unscorable_answers"
		case "not_model":
			return "degraded", "unscorable_sequence"
		}
	}
	if a == nil || a.Decision != "partial" || a.UsedOutputs != 1 || len(a.Diagnostics) != 1 || !a.Diagnostics[0].Accepted {
		return "error", "insufficient_evidence"
	}
	if len(a.Results) < 2 || a.Prediction == "" || a.Prediction != a.Results[0].Model {
		return "error", "analysis_failed"
	}
	covered := false
	referenceModel := dubiasReferenceModel(expected, a.Results)
	for i, candidate := range a.Results {
		if candidate.Model == "" || math.IsNaN(candidate.Score) || math.IsInf(candidate.Score, 0) || (i > 0 && candidate.Score > a.Results[i-1].Score) {
			return "error", "analysis_failed"
		}
		if candidate.Model == referenceModel {
			covered = true
		}
	}
	if !covered {
		return "error", "model_not_in_reference"
	}
	if a.Prediction == referenceModel {
		return "normal", "fingerprint_match"
	}
	return "degraded", "fingerprint_mismatch"
}

// DubiasVerdict preserves the policy for historical three-sample analyses.
func DubiasVerdict(expected string, a *lmfpd.Analysis) (string, string) {
	// This policy applies only to a full round. A partial set of replies also
	// produces "unscorable" in strict mode, but is a sampling failure instead.
	if a != nil && len(a.Diagnostics) == 3 {
		switch a.Decision {
		case "unscorable":
			return "degraded", "unscorable_answers"
		case "not_model":
			return "degraded", "unscorable_sequence"
		}
	}
	if a == nil || a.Decision != "scored" || a.UsedOutputs != 3 {
		return "error", "insufficient_evidence"
	}
	referenceModel := dubiasReferenceModel(expected, a.Results)
	covered := false
	for _, candidate := range a.Results {
		if candidate.Model == referenceModel {
			covered = true
		}
	}
	if !covered {
		return "error", "model_not_in_reference"
	}
	if a.ProbabilityStatus != "reference_calibrated" || a.ProbabilityScope == nil || *a.ProbabilityScope != "reference-closed-set" || len(a.Results) < 2 || a.Probability == nil || a.Results[1].Probability == nil {
		return "error", "uncalibrated"
	}
	if *a.Probability < .90 || *a.Probability-*a.Results[1].Probability < .20 {
		return "error", "low_confidence"
	}
	if a.Prediction == referenceModel {
		return "normal", "fingerprint_match"
	}
	return "degraded", "fingerprint_mismatch"
}

func DecodeDubias(answer string) *DubiasResult {
	var result DubiasResult
	if json.Unmarshal([]byte(answer), &result) != nil || result.Detector != DetectorDubias {
		return nil
	}
	return &result
}

// PublicAnswer exposes neither candidate mappings nor untrusted third-party text.
func PublicAnswer(r Record) string {
	if r.Config != nil && r.Config.Detector == DetectorCandy {
		c := r.Candy
		if c == nil {
			c = DecodeCandy(r.Answer)
		}
		if c == nil {
			return "糖果测试未取得有效结果。"
		}
		switch c.Reason {
		case "answer_match":
			return "糖果测试通过：最终答案符合要求。"
		case "answer_mismatch":
			return "糖果测试未通过：最终答案不符合要求。"
		default:
			return "糖果测试无法判定。"
		}
	}

	if r.Config == nil || r.Config.Detector != DetectorDubias {
		return "历史检测记录（旧方案）；原始内容仅管理员可见。"
	}
	result := r.Fingerprint
	if result == nil {
		result = DecodeDubias(r.Answer)
	}
	if result == nil {
		return "Dubias 指纹检测：无有效结果。"
	}
	if _, unscorable := publicVerdict(r.Status, result.Reason); unscorable {
		return publicFingerprintResultMessage(result)
	}
	label := "无法判定"
	if r.Status == "normal" {
		label = "指纹一致"
	}
	if r.Status == "degraded" {
		label = "指纹不一致"
	}
	if result.SampleCount == 1 {
		return "单样本指纹检测：" + label + "。按候选排名第一名与配置型号比较，无校准置信概率。结果只反映参考库内的行为相似度，不是模型身份认证或智力结论。"
	}
	return "Dubias 本地指纹检测：" + label + "。判定需要三份可评分的回答。结果只反映参考库内的行为相似度，不是模型身份认证或智力结论。"
}
