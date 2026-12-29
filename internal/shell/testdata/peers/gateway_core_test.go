package core

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-pc-e2ee/protocol/crypto"
	"github.com/0gfoundation/0g-pc-e2ee/protocol/wire"
)

// TestToolShellOldKey seals to a key that tool-shell does not have. The gateway
// must recognize the answer, to seal again to the new one.
func TestToolShellOldKey(t *testing.T) {
	_, oldKey, err := crypto.GenerateRecipientKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, pub, _ := crypto.GenerateRecipientKey()
	req, err := wire.AttachResponseBind(wire.ProfileTool, wire.Request{"tool": json.RawMessage(`"web-search"`), "input": json.RawMessage(`{}`)}, priv)
	if err != nil {
		t.Fatal(err)
	}
	env, err := wire.SealRequestFor(wire.ProfileTool, oldKey, req, nil, "0x"+strings.Repeat("ab", 20), pub)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(env)
	hr, _ := http.NewRequest("POST", "http://"+os.Getenv("PEERS_ADDR")+"/v1/tools/run", bytes.NewReader(b))
	hr.Header.Set("Authorization", "Bearer "+os.Getenv("PEERS_TOKEN"))
	resp, err := http.DefaultClient.Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !isKeyMismatch(&Error{Status: resp.StatusCode, Body: string(body)}) {
		t.Errorf("not taken for an old key: %d %s", resp.StatusCode, body)
	}
}
