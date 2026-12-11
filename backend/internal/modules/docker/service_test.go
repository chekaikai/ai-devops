package docker

import "testing"

func TestValidateIdentifier(t *testing.T) {
	valid := []string{"nginx", "sha256:abc123", "web-1", "a_b.c", "registry.local/app:1.0"}
	for _, value := range valid {
		if err := validateIdentifier(value); err != nil {
			t.Fatalf("%q 应通过校验：%v", value, err)
		}
	}
	invalid := []string{"", "web 1", "web;rm -rf /", "-leading", "a$(id)"}
	for _, value := range invalid {
		if err := validateIdentifier(value); err == nil {
			t.Fatalf("%q 应被拒绝", value)
		}
	}
}

func TestQuoteBlocksShellInjection(t *testing.T) {
	got := quote("web'; rm -rf / #")
	want := `'web'\''; rm -rf / #'`
	if got != want {
		t.Fatalf("quote 结果不符：%s", got)
	}
}

func TestIntegerConversion(t *testing.T) {
	cases := []struct {
		in   any
		want int64
	}{
		{float64(12), 12},
		{"34", 34},
		{int64(56), 56},
		{nil, 0},
		{"bad", 0},
	}
	for _, c := range cases {
		if got := integer64(c.in); got != c.want {
			t.Fatalf("integer64(%v) 期望 %d，实际 %d", c.in, c.want, got)
		}
	}
}
