package intelligence

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

const dubiasRevision = "9db0f219503bbad738f98d26624992486e47108a"
const dubiasDataSHA = "fcb574e118f6ed1a5d60594284125d9fa9c69ff1dc286b7b94fd7bf162646fd2"
const dubiasDataURL = "https://raw.githubusercontent.com/Ikaleio/dubias/" + dubiasRevision + "/data/shared_detector.bin"

//go:embed dubias_bank.json
var dubiasBank []byte

// These aliases describe reference classes, never outgoing request model names.
// The pinned bank at dubiasRevision explicitly labels this class
// "gpt-6-astra/6.1-sol"; do not infer additional aliases from display names.
var dubiasReferenceAliases = []struct{ model, reference string }{
	{"gpt-6.1-sol", "gpt-6-astra"},
}

func dubiasReferenceModel(model string) string {
	model = strings.TrimSpace(model)
	for _, alias := range dubiasReferenceAliases {
		if model == alias.model {
			return alias.reference
		}
	}
	return model
}

// A pinned reference bank and its reviewed aliases are part of the binary.
func DubiasModels() []string {
	var b struct {
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	_ = json.Unmarshal(dubiasBank, &b)
	ids := make([]string, 0, len(b.Models))
	for _, m := range b.Models {
		ids = append(ids, m.ID)
		for _, alias := range dubiasReferenceAliases {
			if alias.reference == m.ID {
				ids = append(ids, alias.model)
			}
		}
	}
	return ids
}

// DubiasRetry describes a failed HTTP attempt that led to another request for
// the same challenge. Only the final attempt contributes an answer or verdict.
type DubiasRetry struct {
	LimitReason string `json:"limit_reason,omitempty"`
	HTTPStatus  int    `json:"http_status"`
	RequestID   string `json:"request_id,omitempty"`
	DelayMS     int64  `json:"delay_ms"`
}

const maxStoredAnswerBytes = 64 << 10

type DubiasSample struct {
	LimitReason   string        `json:"limit_reason,omitempty"`
	AccountID     int64         `json:"account_id,omitempty"`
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
	Source    string `json:"source"`
	Sessions  int    `json:"sessions,omitempty"`
	Successes int    `json:"successes,omitempty"`
}

type DubiasResult struct {
	Selection     *DubiasSelection `json:"selection,omitempty"`
	Detector      string           `json:"detector"`
	SDKRevision   string           `json:"sdk_revision"`
	DataSHA256    string           `json:"data_sha256"`
	BuiltAt       string           `json:"built_at"`
	ExpectedModel string           `json:"expected_model"`
	Reason        string           `json:"reason"`
	Threshold     float64          `json:"threshold"`
	Margin        float64          `json:"minimum_margin"`
	Samples       []DubiasSample   `json:"samples"`
	Analysis      *lmfpd.Analysis  `json:"analysis,omitempty"`
}

type DubiasScorer interface {
	Analyze([]lmfpd.Output, bool) (*lmfpd.Analysis, error)
	BuiltAt() string
}
type DubiasLoader func(context.Context) (DubiasScorer, error)

var dubiasLoadMu sync.Mutex
var dubiasLoaded DubiasScorer

// Load pinned official data once. Only public reference bytes leave this loader;
// API credentials and model samples are never sent to the documentation service.
func LoadDubias(ctx context.Context) (DubiasScorer, error) {
	dubiasLoadMu.Lock()
	defer dubiasLoadMu.Unlock()
	if dubiasLoaded != nil {
		return dubiasLoaded, nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, errors.New("无法读取指纹缓存目录")
	}
	dir := filepath.Join(cache, "sub2api", "dubias", dubiasDataSHA)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, errors.New("无法创建指纹缓存目录")
	}
	target := filepath.Join(dir, "shared_detector.bin")
	valid := func(b []byte) bool { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) == dubiasDataSHA }
	b, err := os.ReadFile(target)
	if err != nil || !valid(b) {
		downloadCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		req, e := http.NewRequestWithContext(downloadCtx, http.MethodGet, dubiasDataURL, nil)
		if e != nil {
			return nil, errors.New("无法构造参考库请求")
		}
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, e := client.Do(req)
		if e != nil {
			return nil, errors.New("指纹参考库不可用")
		}
		defer res.Body.Close()
		b, e = io.ReadAll(io.LimitReader(res.Body, 16*1024*1024+1))
		if e != nil || res.StatusCode != 200 || !valid(b) {
			return nil, errors.New("指纹参考库下载失败或校验不匹配")
		}
		f, e := os.CreateTemp(dir, ".detector-*")
		if e != nil {
			return nil, errors.New("无法保存指纹参考库")
		}
		name := f.Name()
		defer os.Remove(name)
		_, e = f.Write(b)
		closeErr := f.Close()
		if e != nil || closeErr != nil {
			return nil, errors.New("无法写入指纹参考库")
		}
		if e = os.Rename(name, target); e != nil {
			return nil, errors.New("无法提交指纹参考库")
		}
	}
	if err = os.WriteFile(filepath.Join(dir, "unified_bank.json"), dubiasBank, 0600); err != nil {
		return nil, errors.New("无法写入指纹元数据")
	}
	d, err := lmfpd.Load(ctx, lmfpd.LoadOptions{Sources: []string{dir}})
	if err != nil {
		return nil, errors.New("无法加载指纹参考库")
	}
	dubiasLoaded = d
	return d, nil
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
	result := &DubiasResult{Selection: selection, Detector: DetectorDubias, SDKRevision: dubiasRevision, DataSHA256: dubiasDataSHA,
		ExpectedModel: c.Model, Threshold: .90, Margin: .20, Samples: []DubiasSample{}}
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
	challenges, err := lmfpd.GenerateChallenges(3)
	if err != nil {
		return finish("challenge_failed")
	}
	outputs := make([]lmfpd.Output, 0, 3)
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
			LimitReason: sampleRecord.SampleLimitReason, RequestID: sampleRecord.RequestID, AccountID: sampleRecord.AccountID, Retries: sampleRecord.SampleRetries,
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
	a, err := d.Analyze(outputs, true)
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
	if result.Analysis == nil || len(outputs) != 3 {
		return finish("analysis_failed")
	}
	r.Status, result.Reason = DubiasVerdict(c.Model, a)
	return finish(result.Reason)
}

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
	referenceModel := dubiasReferenceModel(expected)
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
		return publicFingerprintMessage(result.Reason)
	}
	label := "无法判定"
	if r.Status == "normal" {
		label = "指纹一致"
	}
	if r.Status == "degraded" {
		label = "指纹不一致"
	}
	return "Dubias 本地指纹检测：" + label + "。判定需要三份可评分的回答。结果只反映参考库内的行为相似度，不是模型身份认证或智力结论。"
}
