package schema

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
)

const (
	// GitHubAPIURL is the GitHub GraphQL API endpoint
	GitHubAPIURL = "https://api.github.com/graphql"

	// IntrospectionQuery is the GraphQL introspection query
	IntrospectionQuery = `
	{
	  __schema {
	    queryType { name }
	    mutationType { name }
	    subscriptionType { name }
	    types {
	      ...FullType
	    }
	    directives {
	      name
	      description
	      locations
	      args {
	        ...InputValue
	      }
	    }
	  }
	}
	
	fragment FullType on __Type {
	  kind
	  name
	  description
	  fields(includeDeprecated: true) {
	    name
	    description
	    args {
	      ...InputValue
	    }
	    type {
	      ...TypeRef
	    }
	    isDeprecated
	    deprecationReason
	  }
	  inputFields {
	    ...InputValue
	  }
	  interfaces {
	    ...TypeRef
	  }
	  enumValues(includeDeprecated: true) {
	    name
	    description
	    isDeprecated
	    deprecationReason
	  }
	  possibleTypes {
	    ...TypeRef
	  }
	}
	
	fragment InputValue on __InputValue {
	  name
	  description
	  type { ...TypeRef }
	  defaultValue
	}
	
	fragment TypeRef on __Type {
	  kind
	  name
	  ofType {
	    kind
	    name
	    ofType {
	      kind
	      name
	      ofType {
	        kind
	        name
	        ofType {
	          kind
	          name
	          ofType {
	            kind
	            name
	            ofType {
	              kind
	              name
	              ofType {
	                kind
	                name
	              }
	            }
	          }
	        }
	      }
	    }
	  }
	}`
)

// DownloadSchema downloads the schema using GitHub GraphQL API introspection.
// This is an alias for DownloadIntrospectionSchema for backward compatibility.
func DownloadSchema(outputPath string) error {
	return DownloadIntrospectionSchema(outputPath)
}

// DownloadAndCompressSchema validates and atomically publishes a gzip schema file.
// A valid gzip response from GitHub is stored without recompressing it.
func DownloadAndCompressSchema(outputPath string) error {
	return downloadToFile(outputPath, true)
}

// DownloadToWriter downloads an uncompressed introspection schema.
func DownloadToWriter(w io.Writer) error {
	return DownloadIntrospectionToWriter(w)
}

// DownloadAndCompressToWriter validates and writes a gzip introspection schema.
func DownloadAndCompressToWriter(w io.Writer) error {
	return downloadToWriter(w, true)
}

// DownloadIntrospectionSchema validates and atomically publishes an introspection schema.
// Requires GitHub authentication via 'gh auth login'.
func DownloadIntrospectionSchema(outputPath string) error {
	return downloadToFile(outputPath, false)
}

// DownloadIntrospectionToWriter validates and writes an introspection schema.
func DownloadIntrospectionToWriter(w io.Writer) error {
	return downloadToWriter(w, false)
}

func downloadToWriter(w io.Writer, compress bool) error {
	data, err := downloadIntrospection(compress)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, bytes.NewReader(data)); err != nil {
		return fmt.Errorf("failed to write schema: %w", err)
	}
	return nil
}

func downloadToFile(outputPath string, compress bool) error {
	data, err := downloadIntrospection(compress)
	if err != nil {
		return err
	}
	if err := replaceSchemaFile(outputPath, data); err != nil {
		return fmt.Errorf("failed to publish schema: %w", err)
	}
	return nil
}

func downloadIntrospection(compress bool) ([]byte, error) {
	token, err := exec.Command("gh", "auth", "token").Output()
	if err != nil {
		return nil, fmt.Errorf("failed to get GitHub token (run 'gh auth login'): %w", err)
	}
	client := &http.Client{}
	if compress {
		client.Transport = &http.Transport{DisableCompression: true}
		defer client.CloseIdleConnections()
	}
	return fetchIntrospection(client, string(bytes.TrimSpace(token)), compress)
}

func fetchIntrospection(client *http.Client, token string, compress bool) ([]byte, error) {
	body, err := json.Marshal(map[string]string{"query": IntrospectionQuery})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}
	req, err := http.NewRequest(http.MethodPost, GitHubAPIURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Authorization", "bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if compress {
		// Explicit negotiation keeps net/http from decoding the gzip body.
		req.Header.Set("Accept-Encoding", "gzip")
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned HTTP %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	data := raw
	encoding := resp.Header.Get("Content-Encoding")
	switch encoding {
	case "gzip":
		z, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("failed to open gzip response: %w", err)
		}
		defer z.Close()
		data, err = io.ReadAll(z)
		if err != nil {
			return nil, fmt.Errorf("failed to decompress response: %w", err)
		}
	case "", "identity":
	default:
		return nil, fmt.Errorf("unsupported content encoding %q", encoding)
	}
	if err := validateIntrospection(data); err != nil {
		return nil, err
	}
	if !compress {
		return data, nil
	}
	if encoding == "gzip" {
		return raw, nil
	}

	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if _, err := z.Write(data); err != nil {
		return nil, fmt.Errorf("failed to compress response: %w", err)
	}
	if err := z.Close(); err != nil {
		return nil, fmt.Errorf("failed to finish compressed response: %w", err)
	}
	return buf.Bytes(), nil
}

func validateIntrospection(body []byte) error {
	var response struct {
		Errors json.RawMessage
		Data   struct {
			Schema *struct {
				QueryType struct{ Name string }
				Types     []json.RawMessage
			} `json:"__schema"`
		}
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return fmt.Errorf("failed to parse response as JSON: %w", err)
	}
	if len(response.Errors) != 0 {
		return fmt.Errorf("GraphQL errors: %s", response.Errors)
	}
	if s := response.Data.Schema; s == nil || s.QueryType.Name == "" || len(s.Types) == 0 {
		return fmt.Errorf("missing GraphQL introspection schema")
	}
	return nil
}

func replaceSchemaFile(path string, data []byte) error {
	mode := os.FileMode(0600)
	info, err := os.Stat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("output path is not a regular file: %s", path)
		}
		mode = info.Mode().Perm()
		// Publish to the target of an existing symlink, as ordinary file writes do.
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	f, err := os.CreateTemp(filepath.Dir(path), ".schema-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
