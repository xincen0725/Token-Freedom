package egress_test

import (
	"encoding/json"
)

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

func jsonUnmarshal(t interface{ Fatal(...any) }, raw []byte, out any) {
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatal(err)
	}
}
