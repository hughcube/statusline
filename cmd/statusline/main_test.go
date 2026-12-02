package main

import (
	"flag"
	"io"
	"testing"
)

// The observe flag is the only contract in this binary that a launcher types by
// hand, and it had no test: dropping IsBoolFlag would make a bare --observe exit
// 2 and blank the line, and un-normalising the blank value would make a flag the
// user typed fall back to the environment.
func TestObserveFlagParsing(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{nil, ""},                                       // absent: defer to STATUSLINE_OBSERVE
		{[]string{"--observe"}, "true"},                 // bare form must not exit 2
		{[]string{"--observe=1"}, "1"},                  //
		{[]string{"--observe=off"}, "off"},              // one frame off, beats the environment
		{[]string{"--observe="}, "true"},                // explicit empty is still "on"
		{[]string{"--observe=  "}, "true"},              // blank is still "on"
		{[]string{"--observe", "--observe=off"}, "off"}, // last one wins, like every flag
	}
	for _, c := range cases {
		fs := flag.NewFlagSet("bar", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var v observeFlag
		fs.Var(&v, "observe", "")
		if err := fs.Parse(c.args); err != nil {
			t.Fatalf("Parse(%q) 失败: %v", c.args, err)
		}
		if got := string(v); got != c.want {
			t.Fatalf("Parse(%q) = %q, want %q", c.args, got, c.want)
		}
	}
}

// The removed per-agent spellings must stay removed: they are not silently
// accepted, and they are not silently ignored either -- the flag set rejects
// them, which is what makes a stale command visible instead of quietly wrong.
func TestRemovedObserveSpellingsAreRejected(t *testing.T) {
	for _, arg := range []string{"--observe-agy", "--observe-cb"} {
		fs := flag.NewFlagSet("bar", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var v observeFlag
		fs.Var(&v, "observe", "")
		if err := fs.Parse([]string{arg}); err == nil {
			t.Fatalf("%s 应该被拒绝，实际被接受了", arg)
		}
	}
}
