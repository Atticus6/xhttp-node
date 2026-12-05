package platform

import (
	"reflect"
	"testing"
)

func TestNormalizeHosts(t *testing.T) {
	got := normalizeHosts([]string{
		"https://App.Example.com/path",
		"app.example.com:8443",
		" app.example.com. ",
		"other.example.com",
	})
	want := []string{"app.example.com", "other.example.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalizeHosts = %v，期望 %v", got, want)
	}
}

func TestDetectHostsPrecedence(t *testing.T) {
	t.Setenv("PUBLIC_HOSTS", "a.example.com, b.example.com")
	t.Setenv("PUBLIC_HOST", "ignored.example.com")
	t.Setenv("NF_HOSTS", "also-ignored.example.com")
	got := DetectHosts()
	want := []string{"a.example.com", "b.example.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DetectHosts = %v，期望 %v", got, want)
	}
}
