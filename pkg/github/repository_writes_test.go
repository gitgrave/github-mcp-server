package github

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Check the request count as well as the result so rejected inputs can't silently
// create a branch, a blob or a tag object before returning an error.
func runRepositoryWrite(t *testing.T, tool inventory.ServerTool, args map[string]any, handlers map[string]http.HandlerFunc, wantRequests int) *mcp.CallToolResult {
	t.Helper()
	client := MockHTTPClientWithHandlers(handlers)
	counter := &repositoryRequestCountingTransport{inner: client.Transport}
	client.Transport = counter
	deps := BaseDeps{Client: mustNewGHClient(t, client)}
	request := createMCPRequest(args)
	result, err := tool.Handler(deps)(ContextWithDeps(t.Context(), deps), &request)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, wantRequests, counter.count)
	return result
}

func TestCreateTag(t *testing.T) {
	tool := CreateTag(translations.NullTranslationHelper)
	assert.False(t, tool.Tool.Annotations.ReadOnlyHint)
	commit := strings.Repeat("a", 40)
	tagSHA := strings.Repeat("b", 40)
	const tag = "release/v1.0"
	args := map[string]any{"owner": "o", "repo": "r", "tag": tag, "sha": commit, "message": "Release v1"}
	t.Run("annotated tag references the new tag object", func(t *testing.T) {
		result := runRepositoryWrite(t, tool, args, map[string]http.HandlerFunc{
			"POST /repos/o/r/git/tags": expectRequestBody(t, map[string]any{
				"tag": tag, "object": commit, "message": "Release v1", "type": "commit",
			}).andThen(mockResponse(t, http.StatusCreated, map[string]any{"sha": tagSHA})),
			"POST /repos/o/r/git/refs": expectRequestBody(t, map[string]any{
				"ref": "refs/tags/" + tag, "sha": tagSHA,
			}).andThen(mockResponse(t, http.StatusCreated, map[string]any{
				"ref": "refs/tags/" + tag, "object": map[string]any{"type": "tag", "sha": tagSHA},
			})),
		}, 2)
		require.False(t, result.IsError, result)
		assert.Contains(t, getTextResult(t, result).Text, tagSHA)
	})
	t.Run("tag object failure stops before ref creation", func(t *testing.T) {
		result := runRepositoryWrite(t, tool, args, map[string]http.HandlerFunc{
			"POST /repos/o/r/git/tags": mockResponse(t, http.StatusForbidden, map[string]string{"message": "Forbidden"}),
		}, 1)
		require.True(t, result.IsError)
		assert.Contains(t, getErrorResult(t, result).Text, "failed to create annotated tag object")
	})
	t.Run("existing lightweight tag is never overwritten", func(t *testing.T) {
		result := runRepositoryWrite(t, tool, map[string]any{"owner": "o", "repo": "r", "tag": tag, "sha": commit}, map[string]http.HandlerFunc{
			"POST /repos/o/r/git/refs": expectRequestBody(t, map[string]any{
				"ref": "refs/tags/" + tag, "sha": commit,
			}).andThen(mockResponse(t, http.StatusUnprocessableEntity, map[string]string{"message": "Reference already exists"})),
		}, 1)
		require.True(t, result.IsError)
		assert.Contains(t, getErrorResult(t, result).Text, "Reference already exists")
	})
	for _, invalid := range []struct{ tag, sha string }{
		{"", commit}, {"refs/heads/main", commit}, {"v 1", commit}, {"a/.b", commit}, {"a..b", commit},
		{"v1.lock", commit}, {"a//b", commit}, {"v1", "main"}, {"v1", "abc123"},
	} {
		t.Run("invalid "+invalid.tag+" "+invalid.sha, func(t *testing.T) {
			result := runRepositoryWrite(t, tool, map[string]any{
				"owner": "o", "repo": "r", "tag": invalid.tag, "sha": invalid.sha, "message": "Release",
			}, nil, 0)
			require.True(t, result.IsError)
		})
	}
}

func TestBinaryFileWrites(t *testing.T) {
	single := CreateOrUpdateFile(translations.NullTranslationHelper)
	batch := PushFiles(translations.NullTranslationHelper)
	content := base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', 0x00, 0xff, 0xfe})
	singleArgs := func(encoding, data string) map[string]any {
		return map[string]any{"owner": "o", "repo": "r", "branch": "main", "message": "Add image",
			"path": "logo.png", "encoding": encoding, "content": data}
	}
	batchArgs := func(encoding, data string) map[string]any {
		return map[string]any{"owner": "o", "repo": "r", "branch": "main", "message": "Add files",
			"files": []any{
				map[string]any{"path": "notes", "content": "YWJj", "encoding": "utf-8"},
				map[string]any{"path": "logo.png", "content": data, "encoding": encoding},
			}}
	}
	t.Run("contents API encodes the bytes exactly once", func(t *testing.T) {
		result := runRepositoryWrite(t, single, singleArgs("base64", content), map[string]http.HandlerFunc{
			"GET /repos/o/r/contents/logo.png": mockResponse(t, http.StatusNotFound, map[string]string{"message": "Not Found"}),
			"PUT /repos/o/r/contents/logo.png": expectRequestBody(t, map[string]any{
				"branch": "main", "message": "Add image", "content": content,
			}).andThen(mockResponse(t, http.StatusCreated, `{"content":{"path":"logo.png","sha":"blob"},"commit":{"sha":"new"}}`)),
		}, 2)
		require.False(t, result.IsError, result)
	})
	t.Run("mixed batch creates one commit and keeps text literal", func(t *testing.T) {
		result := runRepositoryWrite(t, batch, batchArgs("base64", content), map[string]http.HandlerFunc{
			"GET /repos/o/r/git/ref/heads/main": mockResponse(t, http.StatusOK, `{"ref":"refs/heads/main","object":{"sha":"base"}}`),
			"GET /repos/o/r/git/commits/base":   mockResponse(t, http.StatusOK, `{"sha":"base","tree":{"sha":"tree"}}`),
			"POST /repos/o/r/git/blobs": expectRequestBody(t, map[string]any{
				"content": content, "encoding": "base64",
			}).andThen(mockResponse(t, http.StatusCreated, `{"sha":"image"}`)),
			"POST /repos/o/r/git/trees": expectRequestBody(t, map[string]any{
				"base_tree": "tree", "tree": []any{
					map[string]any{"path": "notes", "type": "blob", "mode": "100644", "content": "YWJj"},
					map[string]any{"path": "logo.png", "type": "blob", "mode": "100644", "sha": "image"},
				},
			}).andThen(mockResponse(t, http.StatusCreated, `{"sha":"new-tree"}`)),
			"POST /repos/o/r/git/commits": expectRequestBody(t, map[string]any{
				"message": "Add files", "parents": []any{"base"}, "tree": "new-tree",
			}).andThen(mockResponse(t, http.StatusCreated, `{"sha":"new"}`)),
			"PATCH /repos/o/r/git/refs/heads/main": expectRequestBody(t, map[string]any{
				"sha": "new", "force": false,
			}).andThen(mockResponse(t, http.StatusOK, `{"ref":"refs/heads/main","object":{"sha":"new","type":"commit"}}`)),
		}, 6)
		require.False(t, result.IsError, result)
	})
	t.Run("failed blob leaves the branch untouched", func(t *testing.T) {
		result := runRepositoryWrite(t, batch, batchArgs("base64", content), map[string]http.HandlerFunc{
			"GET /repos/o/r/git/ref/heads/main": mockResponse(t, http.StatusOK, `{"ref":"refs/heads/main","object":{"sha":"base"}}`),
			"GET /repos/o/r/git/commits/base":   mockResponse(t, http.StatusOK, `{"sha":"base","tree":{"sha":"tree"}}`),
			"POST /repos/o/r/git/blobs":         mockResponse(t, http.StatusForbidden, `{"message":"Forbidden"}`),
		}, 3)
		require.True(t, result.IsError)
		assert.Contains(t, getErrorResult(t, result).Text, "failed to create blob for logo.png")
	})
	for _, tc := range []struct {
		tool inventory.ServerTool
		args func(string, string) map[string]any
	}{{single, singleArgs}, {batch, batchArgs}} {
		t.Run(tc.tool.Tool.Name+" validates before writing", func(t *testing.T) {
			for _, encoding := range []string{"base64", "hex"} {
				result := runRepositoryWrite(t, tc.tool, tc.args(encoding, "bad!"), nil, 0)
				require.True(t, result.IsError)
				if encoding == "base64" {
					assert.Contains(t, getErrorResult(t, result).Text, "invalid base64 content")
				} else {
					assert.Contains(t, getErrorResult(t, result).Text, "unsupported encoding")
				}
			}
		})
	}
}
