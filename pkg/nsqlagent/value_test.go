package nsqlagent

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

func TestValueRoundTrip(t *testing.T) {
	invalidText := string([]byte{0xff, 'x', 0xfe})
	for _, test := range []struct {
		name  string
		value any
		wire  string
	}{
		{"null", nil, `null`},
		{"text", "汉字\n🙂", `"汉字\n🙂"`},
		{"invalidUTF8", invalidText, `{"s":"/3j+"}`},
		{"maxInt64", int64(math.MaxInt64), `{"i":"9223372036854775807"}`},
		{"minInt64", int64(math.MinInt64), `{"i":"-9223372036854775808"}`},
		{"float", 1.25, `{"f":1.25}`},
		{"negativeZero", math.Copysign(0, -1), `{"f":-0}`},
		{"NaN", math.NaN(), `{"f":"NaN"}`},
		{"positiveInf", math.Inf(1), `{"f":"+Inf"}`},
		{"negativeInf", math.Inf(-1), `{"f":"-Inf"}`},
		{"blob", []byte{0, 255, 10}, `{"b":"AP8K"}`},
		{"emptyBlob", []byte{}, `{"b":""}`},
		{"nilBlob", []byte(nil), `{"b":""}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			encoded, err := json.Marshal(Value{Any: test.value})
			if err != nil || string(encoded) != test.wire {
				t.Fatalf("编码为 %s，预期 %s，错误 %v", encoded, test.wire, err)
			}
			var decoded Value
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			if reflect.TypeOf(decoded.Any) != reflect.TypeOf(test.value) {
				t.Fatalf("解码类型 %T，预期 %T", decoded.Any, test.value)
			}
			if original, ok := test.value.(float64); ok {
				got := decoded.Any.(float64)
				if math.IsNaN(original) && math.IsNaN(got) {
					return
				}
				if math.Float64bits(got) != math.Float64bits(original) {
					t.Fatalf("解码为 %g，预期 %g", got, original)
				}
			} else if !SameValue(decoded.Any, test.value) {
				t.Fatalf("解码为 %#v，预期 %#v", decoded.Any, test.value)
			}
		})
	}
}

func TestValueRejectsInvalidEncoding(t *testing.T) {
	for _, value := range []any{true, 1, float32(1), map[string]any{}, []int{1}} {
		if _, err := json.Marshal(Value{Any: value}); err == nil {
			t.Errorf("接受了不支持的值类型 %T", value)
		}
	}
	for _, input := range []string{
		`true`, `123`, `{}`, `{"i":1}`, `{"i":null}`, `{"i":"9223372036854775808"}`,
		`{"b":"!"}`, `{"f":"1.5"}`, `{"f":null}`, `{"f":"Infinity"}`, `{"f":1,"i":"1"}`, `{"z":""}`,
	} {
		if err := json.Unmarshal([]byte(input), new(Value)); err == nil {
			t.Errorf("接受了无效的行值 %s", input)
		}
	}
}
