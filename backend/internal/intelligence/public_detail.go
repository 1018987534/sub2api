package intelligence

import (
	"math"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
)

// PublicRecordDetail is an explicit customer DTO. Never embed Record, Config,
// DubiasResult or an SDK analysis here: they contain private routing identities.
type PublicRecordDetail struct {
	Detector        string             `json:"detector,omitempty"`
	Candy           *PublicCandy       `json:"candy,omitempty"`
	ID              int64              `json:"id"`
	GroupID         int64              `json:"group_id"`
	Status          string             `json:"status"`
	Unscorable      bool               `json:"unscorable,omitempty"`
	Answer          string             `json:"answer"` // Compatibility with already-open monitor pages.
	Model           string             `json:"model"`
	ReasoningEffort string             `json:"reasoning_effort"`
	CheckedAt       time.Time          `json:"checked_at"`
	DurationMS      int64              `json:"duration_ms"`
	Protocol        string             `json:"protocol,omitempty"`
	Fingerprint     *PublicFingerprint `json:"fingerprint,omitempty"`
}

type PublicCandy struct {
	Message    string `json:"message"`
	Question   string `json:"question"`
	Answer     string `json:"answer"`
	Expected   string `json:"expected"`
	RetryCount int    `json:"retry_count"`
}

// Use only labels from the reviewed, embedded reference bank. A stored result
// can contain arbitrary display names, family metadata or private model IDs.
var publicCandidateNames = func() map[string]string {
	names := make(map[string]string, len(pinnedDubiasBank.Models))
	for _, model := range pinnedDubiasBank.Models {
		names[model.ID] = model.DisplayName
	}
	return names
}()

type PublicCandidate struct {
	DisplayName string   `json:"display_name"`
	Probability *float64 `json:"probability"`
}

type PublicFingerprint struct {
	SampleCount       int               `json:"sample_count,omitempty"`
	Candidates        []PublicCandidate `json:"candidates,omitempty"`
	Message           string            `json:"message"`
	ReferenceVersion  string            `json:"reference_version,omitempty"`
	Probability       *float64          `json:"probability"`
	SecondProbability *float64          `json:"second_probability"`
	Threshold         *float64          `json:"threshold"`
	MinimumMargin     *float64          `json:"minimum_margin"`
	UsedOutputs       *int              `json:"used_outputs"`
	Samples           []PublicSample    `json:"samples"`
}

type PublicSample struct {
	RetryCount     int    `json:"retry_count,omitempty"`
	ExpectedCount  int    `json:"expected_count"`
	ParsedNumbers  *int   `json:"parsed_numbers"`
	MinimumNumbers *int   `json:"minimum_numbers"`
	Accepted       *bool  `json:"accepted"`
	Answer         string `json:"answer"`
	AnswerState    string `json:"answer_state"` // numeric, empty, withheld
	Message        string `json:"message,omitempty"`
}

// Account protection uses the saved status. The public chart and detail show
// only the fingerprint verdict, using the existing gray status for older clients.
func publicVerdict(status, reason string) (string, bool) {
	if status == "degraded" && (reason == "sample_failed" || reason == "unscorable_answers" || reason == "unscorable_sequence") {
		return "error", true
	}
	return status, false
}

func NewPublicRecordDetail(r Record) PublicRecordDetail {
	detail := PublicRecordDetail{ID: r.ID, GroupID: r.GroupID, Status: r.Status,
		Answer: PublicAnswer(r), CheckedAt: r.CheckedAt, DurationMS: r.DurationMS}
	if r.Config == nil {
		return detail
	}
	detail.Detector = r.Config.Detector
	// These are the saved request model and effort already shown on the public
	// timeline, never a predicted model or a reference class/display-name alias.
	detail.Model, detail.ReasoningEffort = r.Config.Model, r.Config.ReasoningEffort
	switch r.Config.Protocol {
	case "responses", "chat_completions", "messages":
		detail.Protocol = r.Config.Protocol
	}
	if r.Config.Detector == DetectorCandy {
		result := r.Candy
		if result == nil {
			result = DecodeCandy(r.Answer)
		}
		candy := &PublicCandy{Message: "糖果测试未取得有效结果。", Question: CandyPrompt, Expected: "21"}
		if result != nil {
			candy.RetryCount = len(result.Sample.Retries)
			// Numeric-only projection: untrusted text can identify a private source.
			value := strings.TrimSpace(norm.NFKC.String(result.Answer))
			if len(value) > 0 && len(value) <= 12 {
				safe := true
				for _, r := range value {
					if r < '0' || r > '9' {
						safe = false
						break
					}
				}
				if safe {
					candy.Answer = value
				}
			}
			switch result.Reason {
			case "answer_match":
				candy.Message = "糖果测试通过：最终答案符合要求。"
			case "answer_mismatch":
				candy.Message = "糖果测试未通过：最终答案不符合要求。"
			case "sample_failed":
				detail.Status, detail.Unscorable = "error", true
				candy.Message = "糖果测试请求未取得有效回答，无法判定。"
			}
		}
		detail.Answer = candy.Message
		detail.Candy = candy
		return detail
	}
	if r.Config.Detector != DetectorDubias {
		return detail
	}
	result := r.Fingerprint
	if result == nil {
		result = DecodeDubias(r.Answer)
	}
	if result == nil || result.Detector != DetectorDubias {
		return detail
	}
	detail.Status, detail.Unscorable = publicVerdict(r.Status, result.Reason)
	f := &PublicFingerprint{SampleCount: 3, Message: publicFingerprintResultMessage(result), Samples: []PublicSample{}}
	single := result.SampleCount == 1
	if single {
		f.SampleCount = 1
	}
	if version, err := time.Parse(time.RFC3339Nano, result.BuiltAt); err == nil {
		f.ReferenceVersion = version.UTC().Format(time.RFC3339Nano)
	}
	if !single && result.Threshold > 0 {
		f.Threshold = publicProbability(result.Threshold)
	}
	if !single && result.Margin > 0 {
		f.MinimumMargin = publicProbability(result.Margin)
	}
	a := result.Analysis
	if a != nil {
		if a.UsedOutputs >= 0 && a.UsedOutputs <= f.SampleCount {
			used := a.UsedOutputs
			f.UsedOutputs = &used
		}
		calibrated := !single && a.Decision == "scored" && a.ProbabilityStatus == "reference_calibrated" && a.ProbabilityScope != nil && *a.ProbabilityScope == "reference-closed-set"
		partial := single && a.Decision == "partial" && a.UsedOutputs == 1
		if calibrated || partial {
			if calibrated && a.Probability != nil {
				f.Probability = publicProbability(*a.Probability)
			}
			if calibrated && len(a.Results) > 1 && a.Results[1].Probability != nil {
				f.SecondProbability = publicProbability(*a.Results[1].Probability)
			}
			// Match the admin top five in saved order, including low-confidence
			// scores. Never promote a lower rank over an unknown reference.
			// A refreshed bank may split a previously merged class. Suppress
			// changed labels until reviewed, without relabelling older results.
			updated := newerDubias(result.BuiltAt, pinnedDubiasBank.BuiltAt)
			for _, result := range a.Results[:min(5, len(a.Results))] {
				name := publicCandidateNames[result.Model]
				if name == "" || (updated && name != result.DisplayName) {
					break
				}
				candidate := PublicCandidate{DisplayName: name}
				if calibrated && result.Probability != nil {
					candidate.Probability = publicProbability(*result.Probability)
				}
				f.Candidates = append(f.Candidates, candidate)
			}
		}
	}
	for index, sample := range result.Samples {
		if index == f.SampleCount {
			break
		}
		s := PublicSample{ExpectedCount: sample.ExpectedCount}
		// The pinned challenge generator only requests 292..332 numbers. Do not
		// turn unexpected stored fields into customer text or large allocations.
		if s.ExpectedCount < 292 || s.ExpectedCount > 332 {
			s.ExpectedCount = 0
		}
		if sample.AnswerOmitted {
			s.AnswerState = "withheld"
		} else {
			s.Answer, s.AnswerState = publicNumericAnswer(sample.Answer)
		}
		s.RetryCount = len(sample.Retries)
		s.Message = publicSampleMessage(sample)
		if a != nil {
			for _, d := range a.Diagnostics {
				if d.Index == index {
					if d.ParsedNumbers >= 0 && d.MinimumNumbers >= 0 {
						parsed, minimum, accepted := d.ParsedNumbers, d.MinimumNumbers, d.Accepted
						if !accepted && parsed == 0 && sample.ObservedNumbers > 0 && sample.ObservedNumbers < minimum {
							parsed = sample.ObservedNumbers
						}
						s.ParsedNumbers, s.MinimumNumbers, s.Accepted = &parsed, &minimum, &accepted
					}
					break
				}
			}
		}
		f.Samples = append(f.Samples, s)
	}
	detail.Fingerprint = f
	return detail
}

// Describe the failure without forwarding HTTP details, messages or request IDs.
func publicSampleMessage(sample DubiasSample) string {
	switch sample.ErrorCode {
	case "":
		return ""
	case "http_error":
		if sample.HTTPStatus == 429 {
			return "本题请求受到限流，未取得回答。"
		}
		if sample.HTTPStatus >= 500 && sample.HTTPStatus < 600 {
			return "本题请求遇到服务异常，未取得可评分回答。"
		}
		return "本题请求失败，未取得可评分回答。"
	case "timeout":
		return "本题请求超时，未取得完整回答。"
	case "network_error":
		return "本题遇到网络异常，未取得完整回答。"
	case "response_invalid":
		return "本题响应为空、不完整或格式无效，无法评分。"
	case "response_too_large":
		return "本题响应超过大小限制，未取得完整回答。"
	case "cancelled":
		return "本题请求已取消。"
	default:
		return "本次采样未完成，未取得可评分回答。"
	}
}

func publicProbability(value float64) *float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > 1 {
		return nil
	}
	return &value
}

// Only small integers and reviewed separators can cross this boundary. Do not
// extract numbers out of arbitrary text: it can contain addresses or identities.
// Normalizing separators also prevents markup, control sequences and hidden text.
func publicNumericAnswer(answer string) (string, string) {
	if strings.TrimSpace(answer) == "" {
		return "", "empty"
	}
	if len(answer) > 16000 {
		return "", "withheld"
	}
	for _, r := range answer {
		if (r < '0' || r > '9') && !strings.ContainsRune(",;[] \t\n\r，、；", r) {
			return "", "withheld"
		}
	}
	tokens := strings.FieldsFunc(answer, func(r rune) bool { return r < '0' || r > '9' })
	if len(tokens) == 0 || len(tokens) > 2000 {
		return "", "withheld"
	}
	numbers := make([]string, len(tokens))
	for i, token := range tokens {
		v, err := strconv.Atoi(token)
		if err != nil || len(token) > 3 || v < 1 || v > 355 {
			return "", "withheld"
		}
		numbers[i] = strconv.Itoa(v)
	}
	return strings.Join(numbers, ", "), "numeric"
}

func publicFingerprintResultMessage(result *DubiasResult) string {
	if result.SampleCount != 1 {
		return publicFingerprintMessage(result.Reason)
	}
	switch result.Reason {
	case "fingerprint_match":
		return "单样本指纹类别一致：候选第一名符合配置型号，无校准置信概率。"
	case "fingerprint_mismatch":
		return "单样本指纹类别不一致：候选第一名不符合配置型号，无校准置信概率。"
	case "unscorable_answers":
		return "本题已收到回答，但未达到评分要求，单样本指纹无法判定。"
	case "unscorable_sequence":
		return "本题已收到回答，但数字序列不符合评分条件，单样本指纹无法判定。"
	case "insufficient_evidence":
		return "未取得一份有效且可评分的回答，单样本指纹无法判定。"
	default:
		return publicFingerprintMessage(result.Reason)
	}
}

func publicFingerprintMessage(reason string) string {
	switch reason {
	case "fingerprint_match":
		return "与配置型号的参考指纹类别一致。"
	case "fingerprint_mismatch":
		return "与配置型号的参考指纹类别不一致。"
	case "unscorable_answers":
		return "三题均收到回答，可评分的回答不足三份，本轮无法判定。"
	case "unscorable_sequence":
		return "三题均收到回答，数字序列不符合指纹评分条件，本轮无法判定。"
	case "insufficient_evidence":
		return "样本未满足完整评分条件；需要三份有效且可评分的样本。"
	case "low_confidence":
		return "概率或领先幅度未达到判定门槛。"
	case "model_not_in_reference":
		return "检测型号未被当前参考库覆盖，无法判定。"
	case "uncalibrated":
		return "评分未完成概率校准，无法判定。"
	case "sample_failed":
		return "采样未完成，本轮无法判定。"
	case "cancelled_or_timeout":
		return "本轮检测已取消或超时。"
	case "reference_unavailable", "challenge_failed", "analysis_failed":
		return "本轮未能完成指纹评分。"
	default:
		return "本轮未取得可判定结果。"
	}
}
