package schema

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

type responseTransport func(*http.Request) (*http.Response, error)

func (f responseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestFetchIntrospectionValidatesBeforeReturning(t *testing.T) {
	const valid = `{"data":{"__schema":{"queryType":{"name":"Query"},"types":[{"kind":"OBJECT","name":"Query","fields":[{"name":"viewer"}]}]}}}`
	for _, encoded := range []bool{false, true} {
		for _, compressed := range []bool{false, true} {
			for _, tc := range []struct {
				name, body string
				valid      bool
			}{
				{"valid", valid, true},
				{"GraphQL error with partial data", `{"data":{"__schema":null},"errors":[{"message":"failed"}]}`, false},
				{"missing schema", `{"data":{}}`, false},
				{"mis-cased envelope", `{"Data":{"__SCHEMA":{"queryType":{"name":"Query"},"types":[{"kind":"OBJECT","name":"Query","fields":[{"name":"viewer"}]}]}}}`, false},
				{"null type", `{"data":{"__schema":{"queryType":{"name":"Query"},"types":[null]}}}`, false},
				{"missing query root", `{"data":{"__schema":{"queryType":{"name":"Query"},"types":[{"kind":"SCALAR","name":"String"}]}}}`, false},
				{"empty query root", `{"data":{"__schema":{"queryType":{"name":"Query"},"types":[{"kind":"OBJECT","name":"Query","fields":[]}]}}}`, false},
				{"invalid JSON", "not JSON", false},
			} {
				data := []byte(tc.body)
				header := make(http.Header)
				if encoded {
					var buf bytes.Buffer
					z := gzip.NewWriter(&buf)
					if _, err := z.Write(data); err != nil {
						t.Fatal(err)
					}
					if err := z.Close(); err != nil {
						t.Fatal(err)
					}
					data = buf.Bytes()
					header.Set("Content-Encoding", "gzip")
				}
				client := &http.Client{Transport: responseTransport(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader(data))}, nil
				})}
				got, err := fetchIntrospection(client, "fixture-token", compressed)
				if !tc.valid {
					if err == nil || len(got) != 0 {
						t.Errorf("%s (gzip=%t, compress=%t): got %q, %v", tc.name, encoded, compressed, got, err)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				if encoded && compressed && !bytes.Equal(got, data) {
					t.Fatal("native gzip response was changed")
				}
				if compressed {
					z, err := gzip.NewReader(bytes.NewReader(got))
					if err != nil {
						t.Fatal(err)
					}
					got, err = io.ReadAll(z)
					z.Close()
					if err != nil {
						t.Fatal(err)
					}
				}
				if string(got) != valid {
					t.Errorf("schema = %q, want %q", got, valid)
				}
			}
		}
	}
}

func TestReplaceSchemaFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := replaceSchemaFile(path, []byte("new"), 0644); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "new" {
		t.Fatalf("published file = %q, %v", got, err)
	}
}

func TestReplaceSchemaFilePreservesSymlink(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "link.json")
	target := filepath.Join(dir, "target.json")
	if err := os.Symlink("target.json", link); err != nil {
		t.Skipf("cannot create fixture symlink: %v", err)
	}
	for _, want := range []string{"initial", "updated"} {
		if err := replaceSchemaFile(link, []byte(want), 0644); err != nil {
			t.Fatal(err)
		}
		if destination, err := os.Readlink(link); err != nil || destination != "target.json" {
			t.Fatalf("link destination = %q, %v", destination, err)
		}
		if data, err := os.ReadFile(target); err != nil || string(data) != want {
			t.Fatalf("target = %q, %v, want %q", data, err, want)
		}
	}
}

func TestReplaceSchemaFilePreservesReadOnlyOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(path, []byte("old"), 0444); err != nil {
		t.Fatal(err)
	}
	if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		f.Close()
		t.Skip("process can write read-only files")
	}
	if err := replaceSchemaFile(path, []byte("new"), 0644); err == nil {
		t.Fatal("replaced a file that cannot be opened for writing")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "old" {
		t.Fatalf("output file = %q, %v", got, err)
	}
}
