package tests

import (
	"agy/internal/cascade"
	"agy/internal/provider"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestImageReferencesAndToolPayloads(t *testing.T) {
	for _, format := range []string{"anthropic", "openai"} {
		t.Run(format, func(t *testing.T) {
			root := t.TempDir()
			png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1, 2, 3}, 50000)...)
			jpg := append([]byte("\xff\xd8\xff\xe0"), bytes.Repeat([]byte{7, 8, 9}, 900)...)
			for name, data := range map[string][]byte{"image one.PNG": png, "photo.jpeg": jpg} {
				must(t, os.WriteFile(filepath.Join(root, name), data, 0600))
			}
			p, j := base64.StdEncoding.EncodeToString(png), base64.StdEncoding.EncodeToString(jpg)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				n := calls.Add(1)
				if !bytes.Contains(b, []byte(p)) || n == 2 && !bytes.Contains(b, []byte(j)) {
					t.Error("missing image data")
				}
				if format == "openai" {
					if !bytes.Contains(b, []byte("data:image/png;base64,")) || n == 2 && (!bytes.Contains(b, []byte("data:image/jpeg;base64,")) || !bytes.Contains(b, []byte(`"tool_call_id":"id"`))) {
						t.Error("invalid image_url")
					}
					if n == 1 {
						fmt.Fprint(w, `{"choices":[{"message":{"tool_calls":[{"id":"id","function":{"name":"read_file","arguments":"{\"Path\":\"photo.jpeg\"}"}}]}}]}`)
						return
					}
					fmt.Fprint(w, `{"choices":[{"message":{"content":"vision-ok"}}]}`)
				} else {
					var req provider.Request
					if err := json.Unmarshal(b, &req); err != nil {
						t.Error(err)
						return
					}
					if len(req.Messages[0].Content) != 2 || req.Messages[0].Content[1].Source == nil || req.Messages[0].Content[1].Source.MediaType != "image/png" {
						t.Error("missing native user image")
					}
					if n == 1 {
						fmt.Fprint(w, `{"content":[{"type":"tool_use","id":"id","name":"read_file","input":{"Path":"photo.jpeg"}}]}`)
						return
					}
					last := req.Messages[len(req.Messages)-1].Content[0]
					if last.Type != "tool_result" || last.Image == nil || last.Image.MediaType != "image/jpeg" || bytes.Count(b, []byte("cache_control")) != 3 {
						t.Error("missing native tool image or cache markers")
					}
					fmt.Fprint(w, `{"content":[{"type":"text","text":"vision-ok"}]}`)
				}
			}))
			defer srv.Close()
			log := filepath.Join(root, "debug.log")
			out := runCLI(t, root, srv.URL, "compare @\"image one.PNG\"\n/exit\n", "--provider", format, "--api-key", "local-only", "--base-url", srv.URL, "--log-file", log)
			check(t, calls.Load() == 2 && strings.Contains(out, "vision-ok"), calls.Load(), out[:min(len(out), 200)])
			files, _ := filepath.Glob(filepath.Join(stateAt(t, root, testHome(root)), "conversations", "*", "wal.jsonl"))
			check(t, len(files) == 1, files)
			for _, f := range append(files, log) {
				b, err := os.ReadFile(f)
				must(t, err)
				out += string(b)
			}
			check(t, !strings.Contains(out, p[:50]) && !strings.Contains(out, j[:50]), "raw payload leaked")
		})
	}
}
func TestImageValidation(t *testing.T) {
	r := runtimeAt(t)
	for _, x := range []struct {
		name, body string
		valid      bool
	}{
		{"test.gif", "GIF89a123", true}, {"valid.webp", "RIFF1234WEBPVP8 xyz", true}, {"pic.jpg", "\xff\xd8\xff\xee", true}, {"bad.jpeg", "GIF89a123", false}, {"bad.png", "not an image", false}, {"big.png", "\x89PNG\r\n\x1a\n" + strings.Repeat("x", 5<<20), false},
	} {
		must(t, os.WriteFile(filepath.Join(r.Roots[0], x.name), []byte(x.body), 0600))
		result, err := r.Execute(t.Context(), "read_file", json.RawMessage(`{"Path":"`+x.name+`"}`))
		check(t, (err == nil) == x.valid && (result.Image != nil) == x.valid, x.name, err)
	}
}
func TestEffortWire(t *testing.T) {
	for _, format := range []string{"anthropic", "openai"} {
		for _, effort := range []string{"", "low", "medium", "high", "max"} {
			t.Run(format+"/"+effort, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var req map[string]any
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Error(err)
						return
					}
					native, has := req["output_config"].(map[string]any)
					other, sent := req["reasoning_effort"]
					if format == "openai" {
						if has || sent != (effort != "") || sent && other != effort {
							t.Error("OpenAI effort", other)
						}
						fmt.Fprint(w, `{"choices":[{"message":{"content":"done"}}]}`)
					} else {
						if sent || has != (effort != "") || has && native["effort"] != effort {
							t.Error("Anthropic effort", native)
						}
						fmt.Fprint(w, `{"content":[{"type":"text","text":"done"}]}`)
					}
				}))
				defer srv.Close()
				args := []string{"--provider", format, "--base-url", srv.URL, "--api-key", "local-only", "-p", "test"}
				if effort != "" {
					args = append(args, "--effort", effort)
				}
				check(t, strings.Contains(runCLI(t, t.TempDir(), srv.URL, "", args...), "done"), format, effort)
			})
		}
	}
}
func TestACPUsageToolsAndImmediateCancel(t *testing.T) {
	root := t.TempDir()
	m := cascade.New(filepath.Join(stateAt(t, root, testHome(root)), "conversations"))
	must(t, m.Store.Append("known", "user", "before"))
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q provider.Request
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			return
		}
		if q.Messages[len(q.Messages)-1].Content[0].Text == "cancel me" {
			select {
			case <-r.Context().Done():
			case <-time.After(4 * time.Second):
				t.Error("request not cancelled")
			}
			return
		}
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `{"content":[{"type":"tool_use","id":"read-123","name":"list_directory","input":{"Path":"."}}],"usage":{"input_tokens":3,"cache_read_input_tokens":20,"output_tokens":2}}`)
			return
		}
		fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":4,"cache_read_input_tokens":21,"output_tokens":1}}`)
	}))
	defer srv.Close()
	cmd := cli(root, srv.URL, "acp")
	in, err := cmd.StdinPipe()
	must(t, err)
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	timer := time.AfterFunc(12*time.Second, func() { cmd.Process.Kill() })
	defer timer.Stop()
	defer cmd.Process.Kill()
	dec := json.NewDecoder(out)
	read := func(id int) string {
		var transcript strings.Builder
		for {
			var b json.RawMessage
			must(t, dec.Decode(&b))
			transcript.Write(b)
			var reply struct {
				ID    int
				Error any
			}
			must(t, json.Unmarshal(b, &reply))
			check(t, reply.Error == nil, string(b))
			if reply.ID == id {
				return transcript.String()
			}
		}
	}
	fmt.Fprintln(in, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	check(t, strings.Contains(read(1), "read_file"), "missing tools")
	fmt.Fprintln(in, `{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"known"}}`)
	read(2)
	fmt.Fprintln(in, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"known","prompt":"cancel me"}}
{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"known"}}`)
	check(t, strings.Contains(read(3), `"stopReason":"cancelled"`), "cancel lost")
	fmt.Fprintln(in, `{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"known","prompt":"go"}}`)
	s := read(4)
	for _, want := range []string{`"toolCallId":"read-123"`, `"status":"completed"`, `"cache_read_input_tokens":41`, `"totalTokens":51`, `"stopReason":"end_turn"`} {
		check(t, strings.Contains(s, want), s)
	}
	must(t, in.Close())
	must(t, cmd.Wait())
}
