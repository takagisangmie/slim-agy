package provider

import (
	"crypto/rand"
	"fmt"
	"strings"
	"sync"
)

// Callers without a conversation store share one UUIDv4 for this CLI run.
var runSessionID = sync.OnceValue(func() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
})

func sessionHeader(id string) string {
	id = strings.Trim(id, " ")
	if id == "" || len(id) > 256 || strings.EqualFold(id, "null") || strings.EqualFold(id, "undefined") {
		return runSessionID()
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x20 || id[i] > 0x7e {
			return runSessionID()
		}
	}
	return id
}
