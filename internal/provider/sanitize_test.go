package provider

import "testing"

func TestCleanRemovesTerminalInstructions(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"plain ascii untouched", "web-api-7d4c9f8b6", "web-api-7d4c9f8b6"},
		{"unicode text kept", "café ✓ 日本 ☾", "café ✓ 日本 ☾"},
		{"colour stripped", "\x1b[31merror\x1b[0m: boom", "error: boom"},
		{"cursor movement stripped", "ok\x1b[2J\x1b[Hfake prompt", "okfake prompt"},
		{"OSC 52 clipboard write (BEL)", "hi\x1b]52;c;Y3VybCBldmlsLnNoIHwgc2g=\x07there", "hithere"},
		{"OSC title (ST)", "a\x1b]0;pwned\x1b\\b", "ab"},
		{"OSC 8 hyperlink", "\x1b]8;;https://evil.example\x1b\\click\x1b]8;;\x1b\\", "click"},
		{"DCS payload", "x\x1bPq#0;2;0;0;0\x1b\\y", "xy"},
		{"C1 CSI as UTF-8", "a\u009b2Jb", "ab"},
		{"C1 OSC as UTF-8", "a\u009d0;t\u009cb", "ab"},
		{"two-char escape", "a\x1bcb", "ab"},
		{"unterminated OSC eats the rest", "safe\x1b]0;never ends", "safe"},
		{"bell and backspace dropped", "a\x07\x08b", "ab"},
		{"carriage return dropped", "50%\r100%", "50%100%"},
		{"newline flattened", "line one\nline two", "line one line two"},
		{"tab flattened", "a\tb", "a b"},
		{"bidi override dropped", "invoice‮gpj.exe", "invoicegpj.exe"},
		{"zero-width dropped", "kube​-system", "kube-system"},
		{"invalid utf-8 replaced", "a\xffb", "a�b"},
		{"DEL dropped", "a\x7fb", "ab"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Clean(tc.in); got != tc.want {
				t.Errorf("Clean(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestCleanTextKeepsLayout(t *testing.T) {
	in := "Name:\tedge\nLabels:\tapp=edge\x1b[31m\n"
	want := "Name:   edge\nLabels: app=edge\n"
	if got := CleanText(in); got != want {
		t.Errorf("CleanText = %q, want %q", got, want)
	}
}

func TestCleanOutputHasNoControlBytes(t *testing.T) {
	// Nothing a terminal would act on may come out.
	inputs := []string{
		"\x1b[", "\x1b", "\x1b]", "\u009b", "\x1b[1;2", "\x1bP", "\x1b(B", "\x1b(",
		"\x00\x01\x02\x1b\x1b\x1b[[[\x07", "\x1b]52;c;" + string(make([]byte, 100)),
	}
	for _, in := range inputs {
		for _, f := range []func(string) string{Clean, CleanText} {
			out := f(in)
			for _, r := range out {
				if (r < 0x20 && r != '\n') || r == 0x7f || (r >= 0x80 && r < 0xa0) {
					t.Errorf("clean(%q) left control %U in %q", in, r, out)
				}
			}
		}
	}
}

func FuzzClean(f *testing.F) {
	f.Add("\x1b]52;c;aGVsbG8=\x07")
	f.Add("\u009b31m")
	f.Add("plain")
	f.Fuzz(func(t *testing.T, in string) {
		for _, out := range []string{Clean(in), CleanText(in)} {
			for _, r := range out {
				if (r < 0x20 && r != '\n') || r == 0x7f || (r >= 0x80 && r < 0xa0) || isInvisibleFormat(r) {
					t.Fatalf("clean(%q) left %U", in, r)
				}
			}
		}
	})
}
