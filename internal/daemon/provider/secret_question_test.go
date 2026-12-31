package provider

import (
	"encoding/json"
	"testing"
)

func TestCodexMarksSecretQuestions(t *testing.T) {
	got := parseClarifyQuestions([]json.RawMessage{
		json.RawMessage(`{"id":"a","header":"A","question":"Password?","isOther":true,"isSecret":true,"options":null}`),
		json.RawMessage(`{"id":"b","header":"B","question":"Name?","isOther":true,"isSecret":false}`),
		json.RawMessage(`{"id":"c","header":"C","question":"Place?"}`),
	})
	if len(got) != 3 || !got[0].Secret || got[1].Secret || got[2].Secret {
		t.Errorf("%+v", got)
	}
}
