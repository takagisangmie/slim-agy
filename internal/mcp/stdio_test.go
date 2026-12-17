package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run the test executable as both a protocol peer and a grandchild. Each
// holds a loopback socket so cleanup can be checked without OS-specific APIs.
func TestPeer(t *testing.T) {
	mode := os.Getenv("SLIM_TEST_PEER")
	if mode == "" {
		return
	}
	if len(os.Args) < 3 || os.Args[2] != "--" || os.Getenv("SLIM_MARKER") != "abc" {
		os.Exit(3)
	}
	listen := func(name string) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Exit(4)
		}
		if os.WriteFile(name, []byte(l.Addr().String()), 0600) != nil {
			os.Exit(5)
		}
		go func() {
			for {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				conn.Close()
			}
		}()
	}
	if mode == "child" {
		listen("child")
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	header := mode == "legacy"
	send := func(b string) {
		if header {
			fmt.Printf("Content-Length: %d\r\nContent-Type: application/json\r\n\r\n%s", len(b), b)
		} else {
			fmt.Println(b)
		}
	}
	in := bufio.NewReader(os.Stdin)
	for _, method := range []string{"initialize", "notifications/initialized", "tools/list", "tools/call", "resources/list", "resources/read", "hang"} {
		line, err := in.ReadString('\n')
		if err != nil {
			os.Exit(6)
		}
		if header {
			var n int
			if _, err = fmt.Sscanf(line, "Content-Length: %d", &n); err != nil {
				os.Exit(7)
			}
			if blank, _ := in.ReadString('\n'); blank != "\r\n" {
				os.Exit(8)
			}
			b := make([]byte, n)
			if _, err = io.ReadFull(in, b); err != nil {
				os.Exit(9)
			}
			line = string(b)
		}
		var q struct {
			JSONRPC, Method string
			ID              int
			Params          object
		}
		if json.Unmarshal([]byte(line), &q) != nil || q.JSONRPC != "2.0" || q.Method != method {
			os.Exit(10)
		}
		switch method {
		case "initialize":
			if q.Params["protocolVersion"] == nil {
				os.Exit(11)
			}
			listen("parent")
			cmd := exec.Command(os.Args[0], "-test.run=^TestPeer$", "--")
			cmd.Env = append(os.Environ(), "SLIM_TEST_PEER=child")
			if cmd.Start() != nil {
				os.Exit(12)
			}
		case "notifications/initialized":
			if q.ID != 0 {
				os.Exit(13)
			}
			continue
		case "tools/list":
			send(`{"jsonrpc":"2.0","method":"notifications/message","params":{}}`)
		case "tools/call":
			if q.Params["name"] != "echo" {
				os.Exit(14)
			}
		case "resources/read":
			if q.Params["uri"] != "file:///sample" {
				os.Exit(15)
			}
		case "hang":
			time.Sleep(time.Minute)
			os.Exit(16)
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"method":%q,"marker":"✓"}}`, q.ID, method))
	}
	os.Exit(0)
}
func TestStdioLifecycle(t *testing.T) {
	for _, mode := range []string{"ndjson", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			c := new(Client)
			defer c.Close()
			cfg := Config{Command: exe, Args: []string{"-test.run=^TestPeer$", "--"}, Env: map[string]string{"SLIM_TEST_PEER": mode, "SLIM_MARKER": "abc"}}
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			for _, method := range []string{"tools/list", "tools/call", "resources/list", "resources/read"} {
				data, err := c.Call(ctx, cfg, dir, os.Environ(), method, object{"name": "echo", "uri": "file:///sample"})
				if err != nil || !strings.Contains(string(data), method) || !strings.Contains(string(data), "✓") {
					t.Fatalf("%s: %s %v", method, data, err)
				}
			}
			alive := func(name string) bool {
				addr, _ := os.ReadFile(filepath.Join(dir, name))
				if len(addr) == 0 {
					return false
				}
				// Binding the same address fails while the peer owns the listener.
				l, err := net.Listen("tcp", string(addr))
				if err != nil {
					return true
				}
				l.Close()
				return false
			}
			wait := func(on bool) {
				until := time.Now().Add(4 * time.Second)
				for time.Now().Before(until) {
					if alive("parent") == on && alive("child") == on {
						return
					}
					time.Sleep(20 * time.Millisecond)
				}
				t.Fatalf("process tree was not in expected state alive=%t", on)
			}
			wait(true)
			if mode == "ndjson" {
				deadline, stop := context.WithTimeout(ctx, 150*time.Millisecond)
				defer stop()
				_, err = c.Call(deadline, cfg, dir, nil, "hang", object{})
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("timeout: %v", err)
				}
			} else {
				c.Close()
			}
			wait(false)
		})
	}
}
func TestFrameBounds(t *testing.T) {
	for _, s := range []string{"Content-Length: 16777217\r\n\r\n", "Content-Length: -1\r\n\r\n", "Content-Length: 2\r\nContent-Length: 2\r\n\r\n{}", "Content-Length: 4\r\n\r\n{}"} {
		if _, _, err := readFrame(bufio.NewReader(strings.NewReader(s))); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
}
