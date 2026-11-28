package usage

import (
	"testing"
)

func checkInt(t *testing.T, name string, got *int64, want int64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %d", name, want)
	}
	if *got != want {
		t.Fatalf("%s = %d, want %d", name, *got, want)
	}
}

func checkNil(t *testing.T, name string, got *int64) {
	t.Helper()
	if got != nil {
		t.Fatalf("%s = %d, want nil", name, *got)
	}
}

func TestNormalizeBodyOpenAI(t *testing.T) {
	body := []byte(`{"id":"x","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)
	c, ok := NormalizeBody(body)
	if !ok {
		t.Fatal("usage object not detected")
	}
	checkInt(t, "input", c.Input, 10)
	checkInt(t, "output", c.Output, 5)
	checkInt(t, "total", c.Total, 15)
	checkInt(t, "reported", c.ReportedTot, 15)
	checkNil(t, "cached", c.Cached)
	checkNil(t, "reasoning", c.Reasoning)
	if c.Completeness != CompletenessReported {
		t.Fatalf("completeness = %q, want reported", c.Completeness)
	}
	if c.Source != SourceResponseBody {
		t.Fatalf("source = %q, want response_body", c.Source)
	}
}

func TestNormalizeBodyCachedAndReasoningAreSubsets(t *testing.T) {
	body := []byte(`{"usage":{
		"prompt_tokens":100,"completion_tokens":50,"total_tokens":150,
		"prompt_tokens_details":{"cached_tokens":30},
		"completion_tokens_details":{"reasoning_tokens":20}}}`)
	c, ok := NormalizeBody(body)
	if !ok {
		t.Fatal("usage object not detected")
	}
	checkInt(t, "input", c.Input, 100)
	checkInt(t, "output", c.Output, 50)
	checkInt(t, "cached", c.Cached, 30)
	checkInt(t, "reasoning", c.Reasoning, 20)
	// Cached/reasoning must never inflate the canonical total.
	checkInt(t, "total", c.Total, 150)
	checkInt(t, "reported", c.ReportedTot, 150)
}

func TestNormalizeBodyAnthropicIsh(t *testing.T) {
	body := []byte(`{"usage":{
		"input_tokens":100,"output_tokens":50,
		"cache_read_input_tokens":30,"cache_creation_input_tokens":10}}`)
	c, ok := NormalizeBody(body)
	if !ok {
		t.Fatal("usage object not detected")
	}
	// input = input_tokens + cache_read + cache_creation.
	checkInt(t, "input", c.Input, 140)
	checkInt(t, "output", c.Output, 50)
	checkInt(t, "cached", c.Cached, 30)
	checkInt(t, "cache_write", c.CacheWrite, 10)
	checkInt(t, "total", c.Total, 190)
	checkNil(t, "reported", c.ReportedTot)
	if c.Completeness != CompletenessReported {
		t.Fatalf("completeness = %q, want reported", c.Completeness)
	}
}

func TestNormalizeBodyPromptCacheHitFallback(t *testing.T) {
	body := []byte(`{"usage":{"input_tokens":10,"output_tokens":5,"prompt_cache_hit_tokens":4}}`)
	c, ok := NormalizeBody(body)
	if !ok {
		t.Fatal("usage object not detected")
	}
	// prompt_cache_hit is a cached counter, not part of the Anthropic
	// input-sum formula.
	checkInt(t, "input", c.Input, 10)
	checkInt(t, "cached", c.Cached, 4)
	checkInt(t, "total", c.Total, 15)
}

func TestNormalizeBodyNumericStrings(t *testing.T) {
	body := []byte(`{"usage":{"prompt_tokens":"12","completion_tokens":"3"}}`)
	c, ok := NormalizeBody(body)
	if !ok {
		t.Fatal("usage object not detected")
	}
	checkInt(t, "input", c.Input, 12)
	checkInt(t, "output", c.Output, 3)
	checkInt(t, "total", c.Total, 15)
}

func TestNormalizeBodyMissing(t *testing.T) {
	for _, body := range [][]byte{
		[]byte(`{"id":"x","choices":[]}`),
		[]byte(`{"usage":null}`),
		[]byte(`not-json`),
		[]byte(``),
	} {
		c, ok := NormalizeBody(body)
		if ok {
			t.Fatalf("body %q reported usage", body)
		}
		if c.Completeness != CompletenessMissing {
			t.Fatalf("body %q completeness = %q, want missing", body, c.Completeness)
		}
		checkNil(t, "total", c.Total)
	}
}

func TestNormalizeBodyPartial(t *testing.T) {
	cases := []struct {
		body  string
		input *int64
		out   *int64
		total int64
	}{
		{`{"usage":{"prompt_tokens":10}}`, intp(10), nil, 10},
		{`{"usage":{"completion_tokens":7}}`, nil, intp(7), 7},
		{`{"usage":{"total_tokens":150}}`, nil, nil, 150},
		{`{"usage":{}}`, nil, nil, 0},
	}
	for _, tc := range cases {
		c, ok := NormalizeBody([]byte(tc.body))
		if !ok {
			t.Fatalf("%s: usage object not detected", tc.body)
		}
		if c.Completeness != CompletenessPartial {
			t.Fatalf("%s: completeness = %q, want partial", tc.body, c.Completeness)
		}
		if tc.input == nil {
			checkNil(t, "input", c.Input)
		} else {
			checkInt(t, "input", c.Input, *tc.input)
		}
		if tc.out == nil {
			checkNil(t, "output", c.Output)
		} else {
			checkInt(t, "output", c.Output, *tc.out)
		}
		if tc.total == 0 {
			checkNil(t, "total", c.Total)
		} else {
			checkInt(t, "total", c.Total, tc.total)
		}
	}
}

func TestNormalizeBodyInvalidValuesBecomeNil(t *testing.T) {
	body := []byte(`{"usage":{
		"prompt_tokens":-5,
		"completion_tokens":"abc",
		"total_tokens":1.5,
		"input_tokens":1000000000000000,
		"output_tokens":true}}`)
	c, ok := NormalizeBody(body)
	if !ok {
		t.Fatal("usage object not detected")
	}
	checkNil(t, "input", c.Input)
	checkNil(t, "output", c.Output)
	checkNil(t, "total", c.Total)
	checkNil(t, "reported", c.ReportedTot)
	if c.Completeness != CompletenessPartial {
		t.Fatalf("completeness = %q, want partial", c.Completeness)
	}
}

func TestNormalizeBodyOverflowGuard(t *testing.T) {
	// Valid per-field values near 1e15 must sum without overflowing.
	body := []byte(`{"usage":{"prompt_tokens":999999999999999,"completion_tokens":999999999999999}}`)
	c, ok := NormalizeBody(body)
	if !ok {
		t.Fatal("usage object not detected")
	}
	checkInt(t, "total", c.Total, 1999999999999998)
}

func TestNormalizeStreamBareAndPrefixed(t *testing.T) {
	cases := [][]byte{
		[]byte(`{"usage":{"prompt_tokens":3,"completion_tokens":3}}`),
		[]byte("data: {\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":3}}"),
		[]byte("data:{\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":3}}\n"),
	}
	for _, payload := range cases {
		var acc Counters
		if !NormalizeStreamPayload(payload, &acc) {
			t.Fatalf("payload %q not detected", payload)
		}
		checkInt(t, "input", acc.Input, 3)
		checkInt(t, "output", acc.Output, 3)
		checkInt(t, "total", acc.Total, 6)
		if acc.Source != SourceStreamChunk {
			t.Fatalf("source = %q, want stream_chunk", acc.Source)
		}
		if acc.Completeness != CompletenessReported {
			t.Fatalf("completeness = %q, want reported", acc.Completeness)
		}
	}
}

func TestNormalizeStreamMultiLine(t *testing.T) {
	payload := []byte("event: message\n" +
		"data: {\"id\":\"1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: {\"id\":\"1\",\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\n" +
		"data: [DONE]\n\n")
	var acc Counters
	if !NormalizeStreamPayload(payload, &acc) {
		t.Fatal("usage not detected in multi-line SSE")
	}
	checkInt(t, "input", acc.Input, 10)
	checkInt(t, "output", acc.Output, 5)
	checkInt(t, "total", acc.Total, 15)
}

func TestNormalizeStreamSkipsDoneAndErrors(t *testing.T) {
	for _, payload := range [][]byte{
		[]byte(`data: [DONE]`),
		[]byte("[DONE]"),
		[]byte(`data: {"error":{"message":"boom","code":"x"}}`),
		[]byte(`{"choices":[{"delta":{"content":"hi"}}]}`),
		[]byte(""),
	} {
		acc := Counters{Input: intp(7)}
		if NormalizeStreamPayload(payload, &acc) {
			t.Fatalf("payload %q reported usage", payload)
		}
		checkInt(t, "input kept", acc.Input, 7)
	}
}

func TestNormalizeStreamLastWinsCumulative(t *testing.T) {
	var acc Counters
	if !NormalizeStreamPayload([]byte(`data: {"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`), &acc) {
		t.Fatal("first event not detected")
	}
	if !NormalizeStreamPayload([]byte(`data: {"usage":{"prompt_tokens":20,"completion_tokens":8,"total_tokens":28}}`), &acc) {
		t.Fatal("second event not detected")
	}
	checkInt(t, "input", acc.Input, 20)
	checkInt(t, "output", acc.Output, 8)
	checkInt(t, "total", acc.Total, 28)
	checkInt(t, "reported", acc.ReportedTot, 28)

	// Duplicate final event (same values) must stay idempotent.
	if !NormalizeStreamPayload([]byte(`data: {"usage":{"prompt_tokens":20,"completion_tokens":8,"total_tokens":28}}`), &acc) {
		t.Fatal("duplicate final not detected")
	}
	checkInt(t, "input after duplicate", acc.Input, 20)
	checkInt(t, "output after duplicate", acc.Output, 8)
}

func TestNormalizeStreamFieldWiseMerge(t *testing.T) {
	var acc Counters
	if !NormalizeStreamPayload([]byte(`data: {"usage":{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":3}}}`), &acc) {
		t.Fatal("first event not detected")
	}
	// Later event omits completion and cached: they must be preserved.
	if !NormalizeStreamPayload([]byte(`data: {"usage":{"prompt_tokens":20}}`), &acc) {
		t.Fatal("second event not detected")
	}
	checkInt(t, "input", acc.Input, 20)
	checkInt(t, "output", acc.Output, 5)
	checkInt(t, "cached", acc.Cached, 3)
	checkInt(t, "total", acc.Total, 25)
	if acc.Completeness != CompletenessReported {
		t.Fatalf("completeness = %q, want reported (input+output known)", acc.Completeness)
	}
}

func TestNormalizeStreamMultipleDataLinesOnePayload(t *testing.T) {
	payload := []byte("data: {\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n" +
		"data: {\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":8}}\n")
	var acc Counters
	if !NormalizeStreamPayload(payload, &acc) {
		t.Fatal("usage not detected")
	}
	checkInt(t, "input", acc.Input, 20)
	checkInt(t, "output", acc.Output, 8)
	checkInt(t, "total", acc.Total, 28)
}

func TestNormalizeStreamKeepsEarlierAccumulator(t *testing.T) {
	acc := Counters{
		Input:        intp(10),
		Output:       intp(5),
		Cached:       intp(2),
		Source:       SourceStreamChunk,
		Completeness: CompletenessReported,
	}
	if !NormalizeStreamPayload([]byte(`data: {"usage":{"input_tokens":100,"cache_read_input_tokens":7}}`), &acc) {
		t.Fatal("usage not detected")
	}
	// Anthropic-ish merge: input=100+7, output kept from the earlier event.
	checkInt(t, "input", acc.Input, 107)
	checkInt(t, "output", acc.Output, 5)
	checkInt(t, "cached", acc.Cached, 7)
	checkInt(t, "total", acc.Total, 112)
}

func TestNormalizeNilAccumulator(t *testing.T) {
	if NormalizeStreamPayload([]byte(`{"usage":{"prompt_tokens":1}}`), nil) {
		t.Fatal("nil accumulator must report false")
	}
}
