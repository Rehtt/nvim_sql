package nsqlagent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"unicode/utf8"
)

// Value 将驱动行值编码为可无损还原类型的 JSON。
type Value struct {
	Any any
}

func (v Value) MarshalJSON() ([]byte, error) {
	switch value := v.Any.(type) {
	case nil:
		return []byte("null"), nil
	case string:
		if utf8.ValidString(value) {
			return json.Marshal(value)
		}
		return json.Marshal(map[string]string{"s": base64.StdEncoding.EncodeToString([]byte(value))})
	case int64:
		return json.Marshal(map[string]string{"i": strconv.FormatInt(value, 10)})
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return json.Marshal(map[string]string{"f": strconv.FormatFloat(value, 'g', -1, 64)})
		}
		return json.Marshal(map[string]float64{"f": value})
	case []byte:
		return json.Marshal(map[string]string{"b": base64.StdEncoding.EncodeToString(value)})
	default:
		return nil, fmt.Errorf("不支持的行值类型 %T", value)
	}
}

func (v *Value) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if !utf8.Valid(data) {
		return errors.New("行值的 JSON 必须使用 UTF-8")
	}
	switch {
	case bytes.Equal(data, []byte("null")):
		v.Any = nil
		return nil
	case len(data) > 0 && data[0] == '"':
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		v.Any = value
		return nil
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if len(fields) != 1 {
		return errors.New("行值对象必须包含一个类型标签")
	}
	for tag, raw := range fields {
		value, err := decodeTaggedValue(tag, raw)
		if err != nil {
			return err
		}
		v.Any = value
	}
	return nil
}

func decodeTaggedValue(tag string, raw json.RawMessage) (any, error) {
	if bytes.Equal(raw, []byte("null")) {
		return nil, errors.New("行值标签的内容不能为空")
	}
	if tag == "f" && raw[0] != '"' {
		var value float64
		err := json.Unmarshal(raw, &value)
		return value, err
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	switch tag {
	case "i":
		return strconv.ParseInt(value, 10, 64)
	case "s", "b":
		decoded, err := base64.StdEncoding.DecodeString(value)
		if tag == "s" {
			return string(decoded), err
		}
		return decoded, err
	case "f":
		switch value {
		case "NaN":
			return math.NaN(), nil
		case "+Inf":
			return math.Inf(1), nil
		case "-Inf":
			return math.Inf(-1), nil
		}
	}
	return nil, fmt.Errorf("无效的行值标签或内容 %q", tag)
}
