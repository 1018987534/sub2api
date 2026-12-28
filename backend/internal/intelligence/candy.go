package intelligence

import (
	"context"
	"encoding/json"
	"golang.org/x/text/unicode/norm"
	"strings"
	"time"
)

type CandyResult struct {
	Detector  string           `json:"detector"`
	Reason    string           `json:"reason"`
	Answer    string           `json:"answer"`
	Sample    DubiasSample     `json:"sample"`
	Selection *DubiasSelection `json:"selection,omitempty"`
}

func DecodeCandy(answer string) *CandyResult {
	var result CandyResult
	if json.Unmarshal([]byte(answer), &result) != nil || result.Detector != DetectorCandy {
		return nil
	}
	return &result
}

// Both detectors share fixed-account admission, transport, retries and billing.
// Candy is one question and one verdict; a wrong answer is never retried.
func RunSelectedDetection(parent context.Context, c Config, call SampleCall, loader DubiasLoader, selection *DubiasSelection) Record {
	if c.Detector != DetectorCandy {
		return RunSelectedDubias(parent, c, call, loader, selection)
	}
	start := time.Now()
	c = c.ForExecution()
	ctx, cancel := context.WithTimeout(parent, time.Duration(c.TimeoutSeconds)*time.Second)
	defer cancel()
	r := Record{GroupID: c.GroupID, CheckedAt: start.UTC(), Status: "error"}
	result := &CandyResult{Detector: DetectorCandy, Selection: selection}
	sample := Record{}
	c.Prompt += candyInstruction
	answer, err := call(ctx, c, &sample)
	result.Sample = DubiasSample{AccountID: sample.AccountID, RequestID: sample.RequestID, Retries: sample.SampleRetries, StopReason: sample.SampleStopReason, LimitReason: sample.SampleLimitReason, Prompt: c.Prompt}
	r.AccountID, r.RequestID = sample.AccountID, sample.RequestID
	if err == nil && strings.TrimSpace(answer) == "" {
		err = &SampleError{Code: "response_invalid"}
	}
	if err != nil {
		result.Reason = "sample_failed"
		result.Sample.ErrorCode, result.Sample.HTTPStatus = sampleFailureDiagnostic(ctx, err)
		r.Error = result.Sample.ErrorCode
	} else {
		result.Answer = answer
		if len(answer) <= maxStoredAnswerBytes {
			result.Sample.Answer = answer
		} else {
			result.Answer = ""
			result.Sample.AnswerOmitted = true
		}
		r.Status, result.Reason = "degraded", "answer_mismatch"
		if norm.NFKC.String(strings.TrimSpace(answer)) == "21" {
			r.Status, result.Reason = "normal", "answer_match"
		}
	}
	r.Candy = result
	raw, _ := json.Marshal(result)
	r.Answer = string(raw)
	r.DurationMS = time.Since(start).Milliseconds()
	return r
}

const CandyPrompt = "不使用任何外部工具回答以下问题：在一个黑色的袋子里放有三种口味的糖果，每种糖果有两种不同的形状（圆形和五角星形，不同的形状靠手感可以分辨）。现已知不同口味的糖和不同形状的数量统计如下表。参赛者需要在活动前决定摸出的糖果数目，那么，最少取出多少个糖果才能保证手中同时拥有不同形状的苹果味和桃子味的糖？（同时手中有圆形苹果味匹配五角星桃子味糖果，或者有圆形桃子味匹配五角星苹果味糖果都满足要求）\n         苹果味 桃子味 西瓜味\n圆形     7      9      8\n五角星形 7      6      4"
const candyInstruction = "\n\n请自行推理。回复必须只包含最终最少数量的一个阿拉伯数字整数，不得包含解释、单位、Markdown、多个候选数或计算过程。"
