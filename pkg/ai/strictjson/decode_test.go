package strictjson

import "testing"

func TestDecodeRejectsAmbiguousAndUnknownJSON(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}
	var out payload
	if err := Decode([]byte(`{"name":"ok"}`), &out); err != nil || out.Name != "ok" {
		t.Fatalf("expected valid JSON to decode: err=%v out=%+v", err, out)
	}
	if err := Decode([]byte(`{"name":"a","name":"b"}`), &out); err == nil {
		t.Fatal("expected duplicate key to be rejected")
	}
	if err := Decode([]byte(`{"name":"a"}{"name":"b"}`), &out); err == nil {
		t.Fatal("expected multiple JSON values to be rejected")
	}
	if err := Decode([]byte(`{"name":"a","extra":1}`), &out); err == nil {
		t.Fatal("expected unknown field to be rejected")
	}
}
