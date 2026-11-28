package jsoncompat

import "testing"

func TestUnmarshalConsumesWholeDocument(t *testing.T) {
	for _, suffix := range []string{" invalid", " [", " 42", "\x00"} {
		if _, err := Unmarshal([]byte(`{"a":1}` + suffix)); err == nil {
			t.Errorf("accepted trailing input %q", suffix)
		}
	}
	value, err := Unmarshal([]byte("{\"b\":1.0,\"a\":2}\r\n\t "))
	if err != nil || string(EncodeCompact(value)) != `{"b":1.0,"a":2}` {
		t.Fatalf("ordered document with trailing whitespace: %v, %v", value, err)
	}
}
