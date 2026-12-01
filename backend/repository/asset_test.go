package repository

import (
	"testing"
)

func TestSplitCompanyAssetPath(t *testing.T) {
	tests := []struct {
		in, key, rest string
		ok            bool
	}{
		{"logo.png", "", "", false},
		{"abc/logo.png", "abc", "logo.png", true},
		{"abc/img/logo.png", "abc", "img/logo.png", true},
		{"/logo.png", "", "", false},
		{"abc/", "", "", false},
	}
	for _, tt := range tests {
		key, rest, ok := SplitCompanyAssetPath(tt.in)
		if key != tt.key || rest != tt.rest || ok != tt.ok {
			t.Fatalf("SplitCompanyAssetPath(%q) = %q, %q, %v", tt.in, key, rest, ok)
		}
	}
}
