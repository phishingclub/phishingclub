package service

import "testing"

func TestBroadMailRoles(t *testing.T) {
	got := broadMailRoles([]string{"User.Read.All", "Mail.Read", "Mail.ReadWrite"})
	if len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	if len(broadMailRoles(nil)) != 0 {
		t.Fatalf("expected none")
	}
}
