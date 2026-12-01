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
	mode := os.FileMode(0644)
	if compress {
		mode = 0666 // Match os.Create for new compressed output.
	}
	if err := replaceSchemaFile(outputPath, data, mode); err != nil {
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
	var response, data, schema, queryType map[string]json.RawMessage
	if err := json.Unmarshal(body, &response); err != nil {
		return fmt.Errorf("failed to parse response as JSON: %w", err)
	}
	if errors, present := response["errors"]; present {
		return fmt.Errorf("GraphQL errors: %s", errors)
	}
	var types []map[string]json.RawMessage
	if json.Unmarshal(response["data"], &data) != nil ||
		json.Unmarshal(data["__schema"], &schema) != nil ||
		json.Unmarshal(schema["queryType"], &queryType) != nil ||
		json.Unmarshal(schema["types"], &types) != nil {
		return fmt.Errorf("missing GraphQL introspection schema")
	}
	queryName := introspectionString(queryType["name"])
	if queryName == "" || len(types) == 0 {
		return fmt.Errorf("missing GraphQL introspection query type or type definitions")
	}
	queryFound := false
	for _, entry := range types {
		name, kind := introspectionString(entry["name"]), introspectionString(entry["kind"])
		if name == "" || kind == "" {
			return fmt.Errorf("invalid GraphQL introspection type definition")
		}
		if name == queryName {
			var fields []map[string]json.RawMessage
			if kind != "OBJECT" || json.Unmarshal(entry["fields"], &fields) != nil || len(fields) == 0 {
				return fmt.Errorf("invalid GraphQL introspection query root %q", name)
			}
			for _, field := range fields {
				if introspectionString(field["name"]) == "" {
					return fmt.Errorf("invalid field of GraphQL introspection query root %q", name)
				}
			}
			queryFound = true
		}
	}
	if !queryFound {
		return fmt.Errorf("GraphQL introspection query root %q is absent from types", queryName)
	}
	return nil
}

func introspectionString(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

// Resolve the final component separately so a dangling output symlink
// creates its target rather than being replaced by the published file.
func resolveSchemaPath(path string) (string, os.FileInfo, error) {
	for range 40 {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			dir, name := filepath.Split(path)
			if dir == "" {
				dir = "."
			}
			parent, err := filepath.EvalSymlinks(dir)
			if err != nil {
				return "", nil, err
			}
			return filepath.Join(parent, name), nil, nil
		}
		if err != nil {
			return "", nil, err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			resolved, err := filepath.EvalSymlinks(path)
			return resolved, info, err
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", nil, err
		}
		if filepath.IsAbs(target) {
			path = target
		} else {
			dir, _ := filepath.Split(path)
			path = dir + target
		}
	}
	return "", nil, fmt.Errorf("too many symlinks in schema output path")
}

func replaceSchemaFile(path string, data []byte, mode os.FileMode) error {
	path, info, err := resolveSchemaPath(path)
	if err != nil {
		return err
	}
	if info != nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("output path is not a regular file: %s", path)
		}
		// Rename needs permission on the directory alone. Check the file's
		// write permissions as well, matching the previous in-place write.
		existing, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		if err := existing.Close(); err != nil {
			return err
		}
	}
	privateDir, err := os.MkdirTemp(filepath.Dir(path), ".schema-*")
	if err != nil {
		return err
	}
	defer os.Remove(privateDir)
	tempPath := filepath.Join(privateDir, "output")
	f, err := os.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer os.Remove(tempPath)
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if info != nil {
		if err := f.Chmod(info.Mode().Perm()); err != nil {
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tempPath, path)
}
