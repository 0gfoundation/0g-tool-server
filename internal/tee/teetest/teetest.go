// Package teetest is a false dstack guest agent, for tests on a machine without
// TDX. Its quote has the form of a real one and an event log that replays to it,
// but no signature by Intel.
package teetest

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

const (
	// Key is the signing key that the agent gives out.
	Key = "1111111111111111111111111111111111111111111111111111111111111111"
	// AppID is the app that the event log names.
	AppID = "00112233445566778899aabbccddeeff00112233"
	// AppCompose is the manifest whose hash the quote carries.
	AppCompose = `{"docker_compose_file":"services: {}","runner":"docker-compose"}`
	// kmsRoot is the root key of Phala's KMS, which the gateway knows.
	kmsRoot = "3059301306072a8648ce3d020106082a8648ce3d03010703420004e8e325a477b0bf22800dc927a46c68638938d283fe73d1f9028eeac7028193f3470122193875f598b7addc503e534712ab437b4120776bbac32ddf8897f844ee"
)

// Replies are the agent's answers by method. No function, or one that returns
// nil, is a status 500. A test may change them.
type Replies map[string]func(request map[string]string) any

// Good returns the answers of a well configured CVM.
func Good() Replies {
	return Replies{
		"GetKey": func(r map[string]string) any {
			if purpose, ok := r["purpose"]; r["path"] != "/" || purpose != "" || !ok {
				return nil // the real one would give another key
			}
			return map[string]any{"key": Key, "signature_chain": []string{}}
		},
		"GetQuote": func(r map[string]string) any { return quote(r["report_data"]) },
		"Info": func(map[string]string) any {
			tcb, _ := json.Marshal(map[string]string{"app_compose": AppCompose})
			return map[string]any{"app_id": AppID, "tcb_info": string(tcb)}
		},
	}
}

// Serve starts the agent and returns its socket.
func Serve(t testing.TB, replies Replies) string {
	dir, err := os.MkdirTemp("", "dstack") // t.TempDir can be too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]string
		var answer any
		if reply := replies[r.URL.Path[1:]]; reply != nil && json.NewDecoder(r.Body).Decode(&request) == nil {
			answer = reply(request)
		}
		if answer == nil {
			http.Error(w, "secret-of-dstack", http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(answer)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); os.RemoveAll(dir) })
	return socket
}

type event struct {
	IMR     int    `json:"imr"`
	Type    uint32 `json:"event_type"`
	Digest  string `json:"digest"`
	Event   string `json:"event"`
	Payload string `json:"event_payload"`
}

func quote(reportData string) any {
	composeHash := sha256.Sum256([]byte(AppCompose))
	appID, _ := hex.DecodeString(AppID)
	keyProvider, _ := json.Marshal(map[string]string{"name": "kms", "id": kmsRoot})

	var log []event
	var rtmr3 [48]byte
	for _, e := range []struct {
		name    string
		payload []byte
	}{{"system-preparing", nil}, {"app-id", appID}, {"compose-hash", composeHash[:]}, {"key-provider", keyProvider}, {"system-ready", nil}} {
		const runtime = 0x08000001
		data := binary.LittleEndian.AppendUint32(nil, runtime)
		data = append(append(append(append(data, ':'), e.name...), ':'), e.payload...)
		digest := sha512.Sum384(data)
		rtmr3 = sha512.Sum384(append(rtmr3[:], digest[:]...))
		log = append(log, event{3, runtime, "", e.name, hex.EncodeToString(e.payload)})
	}
	eventLog, _ := json.Marshal(log)

	raw := make([]byte, 700) // offsets as in protocol/attest/tdxquote.go
	raw[232] = 1             // mr_config_id: version 1, then the compose hash
	copy(raw[233:], composeHash[:])
	copy(raw[520:], rtmr3[:])
	data, _ := hex.DecodeString(reportData)
	copy(raw[568:632], data)
	return map[string]string{
		"quote": hex.EncodeToString(raw), "event_log": string(eventLog), "report_data": reportData, "vm_config": `{"vcpu":1}`,
	}
}
