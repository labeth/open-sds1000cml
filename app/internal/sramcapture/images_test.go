// ENGMODEL-OWNER-UNIT: FU-APP-SRAMCAPTURE

package sramcapture

import (
	"bytes"
	"context"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// boardDefines are the build's defines of every image that is no probe.
var boardDefines = []string{"INTERLEAVE", "BURST_RECALL", "HOST_READ_FIX"}

// builtImage is what an image answers in the registers a recall reads.
type builtImage struct{ revision, buffer uint16 }

// builtImages is every image fpga/build.ts builds, with the revision and the
// buffer that fpga/common/top.v gives it with that image's defines.
// TRLC-LINKS: REQ-SDS-033
func builtImages(t *testing.T) map[string]builtImage {
	t.Helper()
	build, err := os.ReadFile("../../../fpga/build.ts")
	if err != nil {
		t.Fatal(err)
	}
	top, err := os.ReadFile("../../../fpga/common/top.v")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]builtImage{}
	for _, m := range regexp.MustCompile(`(?s)\n (\w+):\{dir:'[^']*',files:\[[^]]*\],\s*defines:\[([^]]*)\],([^}]*)\}`).FindAllStringSubmatch(string(build), -1) {
		name, flags := m[1], m[3]
		has := func(f string) bool { return strings.Contains(flags, f+":true") }
		if has("probe") {
			continue
		}
		defs := map[string]bool{}
		for _, d := range slices.Concat(boardDefines, regexp.MustCompile(`\w+`).FindAllString(m[2], -1)) {
			defs[d] = true
		}
		if has("trigger") && !has("bare") {
			defs["UART_TRIGGER"], defs["PROTOCOL_SET"] = true, true
		}
		defs["PRECISION"] = has("precision") || has("box") || has("pick")
		text := activeVerilog(string(top), defs)
		out[name] = builtImage{revision: uint16(number(t, text, `(?m)^\s*13:rd=16'h([0-9a-f]+);`, 16)), buffer: bufferOf(t, text)}
	}
	return out
}

// bufferOf is BUF_WORDS (register 26) in the source an image is built from.
// TRLC-LINKS: REQ-SDS-033
func bufferOf(t *testing.T, text string) uint16 {
	t.Helper()
	if strings.Contains(text, "BUF_WORDS=(1<<BUF_AW)") {
		return 1 << number(t, text, `localparam BUF_AW=(\d+);`, 10)
	}
	return uint16(number(t, text, `localparam BUF_WORDS=(\d+)`, 10))
}

// number is the one number pattern finds in text.
// TRLC-LINKS: REQ-SDS-033
func number(t *testing.T, text, pattern string, base int) uint64 {
	t.Helper()
	m := regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1)
	if len(m) != 1 {
		t.Fatalf("%s: found %d times", pattern, len(m))
	}
	v, err := strconv.ParseUint(m[0][1], base, 16)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// activeVerilog is source with the lines its conditions leave out, for defs.
// TRLC-LINKS: REQ-SDS-033
func activeVerilog(source string, defs map[string]bool) string {
	defs = maps.Clone(defs)
	source = regexp.MustCompile("`(ifn?def|elsif) +\\w+|`(else|endif)").ReplaceAllString(source, "\n$0\n") // each condition on its own line
	type level struct{ outer, on, done bool }
	stack := []level{{on: true}}
	var out strings.Builder
	for line := range strings.Lines(source) {
		words, at := strings.Fields(line), &stack[len(stack)-1]
		word := ""
		if len(words) > 0 {
			word = words[0]
		}
		switch {
		case word == "`ifdef" || word == "`ifndef":
			on := defs[words[1]] == (word == "`ifdef")
			stack = append(stack, level{outer: at.on, on: at.on && on, done: on})
		case word == "`elsif":
			at.on = at.outer && !at.done && defs[words[1]]
			at.done = at.done || defs[words[1]]
		case word == "`else":
			at.on, at.done = at.outer && !at.done, true
		case word == "`endif":
			stack = stack[:len(stack)-1]
		case at.on && word == "`define":
			defs[words[1]] = true
		case at.on:
			out.WriteString(line)
		}
	}
	return out.String()
}

// A frozen record is read whatever image is loaded: every image the build
// makes, with the revision and the read buffer its source gives it. The stream
// images' is of 5120 words, which the recall refused.
// TRLC-LINKS: REQ-SDS-033, REQ-SDS-035
func TestRecallOnEveryImage(t *testing.T) {
	images := builtImages(t)
	if len(images) < 6 {
		t.Fatalf("found the images %v", images)
	}
	for name, im := range images {
		t.Logf("%s: revision %d, buffer %d", name, im.revision, im.buffer)
		f := frozenBus()
		f.revision, f.bufferCapacity = im.revision, im.buffer
		f.staged[15], f.staged[19] = 500, 2
		f.corruptBurstHead = true
		c := client(t, f)
		var dst bytes.Buffer
		if n, err := c.Recall(context.Background(), 0, Words, &dst); err != nil || n != int64(Bytes) {
			t.Errorf("%s: read %d bytes, %v", name, n, err)
			continue
		}
		checkWords(t, dst.Bytes(), f.base, Words)
	}
}
