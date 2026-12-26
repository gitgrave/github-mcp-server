package github

import (
	"context"
	"fmt"
	"strings"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type CreateTagInput struct {
	Owner   string `json:"owner" jsonschema:"Repository owner"`
	Repo    string `json:"repo" jsonschema:"Repository name"`
	Tag     string `json:"tag" jsonschema:"New tag name without the refs/tags/ prefix"`
	SHA     string `json:"sha" jsonschema:"Full commit SHA to tag. Use get_commit to resolve a branch first."`
	Message string `json:"message,omitempty" jsonschema:"Annotation message. Omit for a lightweight tag."`
}

// CreateTag creates a new tag without updating existing refs or publishing a release.
func CreateTag(t translations.TranslationHelperFunc) inventory.ServerTool {
	// Registration adds the owner and repo routing headers to the advertised schema.
	schema, err := inventory.CachedSchemaFor[CreateTagInput](nil)
	if err != nil {
		panic(fmt.Sprintf("failed to generate create_tag input schema: %v", err))
	}
	return NewTool(ToolsetMetadataRepos, mcp.Tool{
		Name:        "create_tag",
		InputSchema: schema,
		Description: t("TOOL_CREATE_TAG_DESCRIPTION", "Create a Git tag at a commit. Supply a message for an annotated tag or omit it for a lightweight tag. Existing tags are never moved."),
		Annotations: &mcp.ToolAnnotations{
			Title:        t("TOOL_CREATE_TAG_USER_TITLE", "Create Git tag"),
			ReadOnlyHint: false,
		},
	}, publicRepositoryWriteScopeAccess(), createTag)
}

func createTag(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input CreateTagInput) (*mcp.CallToolResult, *RepositoryReferenceOutput, error) {
	if input.Owner == "" || input.Repo == "" {
		return utils.NewToolResultError("owner and repo are required"), nil, nil
	}
	if !validTagName(input.Tag) {
		return utils.NewToolResultError("invalid tag name: provide a Git tag name without a refs/ prefix"), nil, nil
	}
	if !looksLikeSHA(input.SHA) {
		return utils.NewToolResultError("sha must be a full commit SHA"), nil, nil
	}
	if input.Message != "" && strings.TrimSpace(input.Message) == "" {
		return utils.NewToolResultError("annotation message cannot be blank"), nil, nil
	}
	client, err := deps.GetClient(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get GitHub client: %w", err)
	}

	// An annotated ref points to the tag object, which in turn points to the commit.
	target := input.SHA
	if input.Message != "" {
		tag, resp, err := client.Git.CreateTag(ctx, input.Owner, input.Repo, github.CreateTag{
			Tag: input.Tag, Message: input.Message, Object: input.SHA, Type: "commit",
		})
		if err != nil {
			return ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to create annotated tag object", resp, err), nil, nil
		}
		_ = resp.Body.Close()
		target = tag.GetSHA()
		if target == "" {
			return utils.NewToolResultError("GitHub returned no SHA for the annotated tag object"), nil, nil
		}
	}
	ref, resp, err := client.Git.CreateRef(ctx, input.Owner, input.Repo, github.CreateRef{
		Ref: "refs/tags/" + input.Tag, SHA: target,
	})
	if err != nil {
		return ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to create tag reference", resp, err), nil, nil
	}
	_ = resp.Body.Close()
	out := repositoryReferenceOutput(ref)
	return MarshalledTextResult(out), out, nil
}

// Reject invalid refs before creating a potentially unreachable tag object.
func validTagName(name string) bool {
	if strings.HasPrefix(name, "refs/") || strings.HasSuffix(name, ".") ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") ||
		strings.ContainsAny(name, "~^:?*[\\") || strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r == 127 }) {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
