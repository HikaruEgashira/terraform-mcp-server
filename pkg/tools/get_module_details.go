// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/hashicorp/terraform-mcp-server/pkg/client"
	"github.com/hashicorp/terraform-mcp-server/pkg/utils"
	log "github.com/sirupsen/logrus"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

const MODULE_BASE_PATH = "registry://modules"

func ModuleDetails(logger *log.Logger) server.ServerTool {
	return server.ServerTool{
		Tool: mcp.NewTool("get_module_details",
			mcp.WithDescription(`Get detailed information about a Terraform module from Registry, Local, or GitHub sources.

Source Auto-Detection based on module format:
- Local: Paths starting with /, ./, ~/ (e.g., "/path/to/module", "./modules/vpc")
- Registry: Standard module ID format (e.g., "terraform-aws-modules/vpc/aws/5.0.0")
- GitHub: URLs or Terraform git source format

Examples:
- Registry: module_id="terraform-aws-modules/vpc/aws/5.0.0"
- Local: module_id="/path/to/module" or module_id="./modules/vpc"
- GitHub (Terraform format): module_id="git::https://github.com/org/repo.git//subdir?ref=v1.0"
- GitHub (URL): module_id="https://github.com/org/repo"
- GitHub (SSH): module_id="git@github.com:org/repo.git"`),
			mcp.WithTitleAnnotation("Retrieve documentation for Terraform modules from Registry, Local, or GitHub"),
			mcp.WithOpenWorldHintAnnotation(true),
			mcp.WithReadOnlyHintAnnotation(true),
			mcp.WithDestructiveHintAnnotation(false),
			mcp.WithString("module_id",
				mcp.Required(),
				mcp.Description("Module identifier (path, registry ID, or git URL)"),
			),
		),
		Handler: func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return moduleDetailsHandler(ctx, request, logger)
		},
	}
}

type parsedModule struct {
	source string
	params map[string]interface{}
}

func parseModuleIdentifier(module string) parsedModule {
	if strings.HasPrefix(module, "/") || 
	   strings.HasPrefix(module, "./") || 
	   strings.HasPrefix(module, "~/") {
		return parsedModule{
			source: "local",
			params: map[string]interface{}{
				"module_path": module,
			},
		}
	}
	
	if strings.HasPrefix(module, "git::") {
		return parseGitModule(module)
	}
	if strings.HasPrefix(module, "git@") {
		return parsedModule{
			source: "git",
			params: map[string]interface{}{
				"repository_url": module,
				"use_git_clone":  true, // SSH always needs git clone
			},
		}
	}
	if strings.HasPrefix(module, "https://") || strings.HasPrefix(module, "http://") {
		if strings.Contains(module, "github.com") {
			return parsedModule{
				source: "git",
				params: map[string]interface{}{
					"repository_url": module,
				},
			}
		}
	}
	if strings.HasPrefix(module, "github.com/") {
		return parsedModule{
			source: "git",
			params: map[string]interface{}{
				"repository_url": "https://" + module,
			},
		}
	}
	
	return parsedModule{
		source: "registry",
		params: map[string]interface{}{
			"module_id": module,
		},
	}
}

func parseGitModule(module string) parsedModule {
	params := make(map[string]interface{})
	
	module = strings.TrimPrefix(module, "git::")
	
	if strings.HasPrefix(module, "ssh://") {
		module = strings.TrimPrefix(module, "ssh://")
		params["use_git_clone"] = true
		
		if strings.Contains(module, "git@") {
			module = strings.Replace(module, "/", ":", 1)
		}
	}
	
	var repoURL string
	var subdirAndRef string
	
	if strings.HasPrefix(module, "http://") || strings.HasPrefix(module, "https://") {
		idx := strings.Index(module, ".git//")
		if idx > 0 {
			repoURL = module[:idx+4] // Include .git
			subdirAndRef = module[idx+6:] // Skip .git//
		} else {
			slashCount := 0
			for i, char := range module {
				if char == '/' {
					slashCount++
					if slashCount >= 3 && i+1 < len(module) && module[i+1] == '/' {
						repoURL = module[:i]
						subdirAndRef = module[i+2:]
						break
					}
				}
			}
			if repoURL == "" {
				repoURL = module
			}
		}
	} else {
		parts := strings.SplitN(module, "//", 2)
		repoURL = parts[0]
		if len(parts) > 1 {
			subdirAndRef = parts[1]
		}
	}
	
	repoURL = strings.TrimSuffix(repoURL, ".git")
	params["repository_url"] = repoURL
	
	if subdirAndRef != "" {
		if strings.Contains(subdirAndRef, "?ref=") {
			subdirParts := strings.SplitN(subdirAndRef, "?ref=", 2)
			if subdirParts[0] != "" {
				params["subdir"] = subdirParts[0]
			}
			if len(subdirParts) > 1 {
				params["ref"] = subdirParts[1]
			}
		} else {
			params["subdir"] = subdirAndRef
		}
	}
	
	return parsedModule{
		source: "git",
		params: params,
	}
}

func moduleDetailsHandler(ctx context.Context, request mcp.CallToolRequest, logger *log.Logger) (*mcp.CallToolResult, error) {
	moduleID, err := request.RequireString("module_id")
	if err != nil {
		return nil, utils.LogAndReturnError(logger, "required input: module_id is required", err)
	}
	
	parsed := parseModuleIdentifier(moduleID)
	
	newRequest := mcp.CallToolRequest{}
	newRequest.Params.Arguments = parsed.params
	
	switch parsed.source {
	case "registry":
		return getModuleDetailsHandler(ctx, newRequest, logger)
	case "local":
		return getLocalModuleDetailsHandler(ctx, newRequest, logger)
	case "git":
		return getGitModuleDetailsHandler(ctx, newRequest, logger)
	default:
		return nil, utils.LogAndReturnError(logger, fmt.Sprintf("unsupported source: %s", parsed.source), nil)
	}
}

func getModuleDetailsHandler(ctx context.Context, request mcp.CallToolRequest, logger *log.Logger) (*mcp.CallToolResult, error) {
	moduleID, err := request.RequireString("module_id")
	if err != nil {
		return nil, utils.LogAndReturnError(logger, "required input: module_id is required", err)
	}
	if moduleID == "" {
		return nil, utils.LogAndReturnError(logger, "required input: module_id cannot be empty", nil)
	}
	moduleID = strings.ToLower(moduleID)

	// Get a simple http client to access the public Terraform registry from context
	httpClient, err := client.GetHttpClientFromContext(ctx, logger)
	if err != nil {
		logger.WithError(err).Error("failed to get http client for public Terraform registry")
		return mcp.NewToolResultError(fmt.Sprintf("failed to get http client for public Terraform registry: %v", err)), nil
	}

	var errMsg string
	response, err := getModuleDetails(httpClient, moduleID, 0, logger)
	if err != nil {
		errMsg = fmt.Sprintf("getting module(s), none found! module_id: %v,", moduleID)
		return nil, utils.LogAndReturnError(logger, errMsg, nil)
	}
	moduleData, err := unmarshalTerraformModule(response)
	if err != nil {
		return nil, utils.LogAndReturnError(logger, "unmarshalling module details", err)
	}
	if moduleData == "" {
		errMsg = fmt.Sprintf("getting module(s), none found! %s please provider a different moduleProvider", errMsg)
		return nil, utils.LogAndReturnError(logger, errMsg, nil)
	}
	return mcp.NewToolResultText(moduleData), nil
}

func getModuleDetails(httpClient *http.Client, moduleID string, currentOffset int, logger *log.Logger) ([]byte, error) {
	uri := "modules"
	if moduleID != "" {
		uri = fmt.Sprintf("modules/%s", moduleID)
	}

	uri = fmt.Sprintf("%s?offset=%v", uri, currentOffset)
	response, err := client.SendRegistryCall(httpClient, "GET", uri, logger)
	if err != nil {
		// We shouldn't log the error here because we might hit a namespace that doesn't exist, it's better to let the caller handle it.
		return nil, fmt.Errorf("getting module(s) for: %v, please provide a different provider name like aws, azurerm or google etc", moduleID)
	}

	// Return the filtered JSON as a string
	return response, nil
}

func unmarshalTerraformModule(response []byte) (string, error) {
	// Handles one module
	var terraformModules client.TerraformModuleVersionDetails
	err := json.Unmarshal(response, &terraformModules)
	if err != nil {
		return "", utils.LogAndReturnError(nil, "unmarshalling module details", err)
	}

	var builder strings.Builder
	builder.WriteString(fmt.Sprintf("# %s/%s/%s\n\n", MODULE_BASE_PATH, terraformModules.Namespace, terraformModules.Name))
	builder.WriteString(fmt.Sprintf("**Description:** %s\n\n", terraformModules.Description))
	builder.WriteString(fmt.Sprintf("**Module Version:** %s\n\n", terraformModules.Version))
	builder.WriteString(fmt.Sprintf("**Namespace:** %s\n\n", terraformModules.Namespace))
	builder.WriteString(fmt.Sprintf("**Source:** %s\n\n", terraformModules.Source))

	// Format Inputs
	if len(terraformModules.Root.Inputs) > 0 {
		builder.WriteString("### Inputs\n\n")
		builder.WriteString("| Name | Type | Description | Default | Required |\n")
		builder.WriteString("|---|---|---|---|---|\n")
		for _, input := range terraformModules.Root.Inputs {
			builder.WriteString(fmt.Sprintf("| %s | %s | %s | `%v` | %t |\n",
				input.Name,
				input.Type,
				input.Description, // Consider cleaning potential newlines/markdown
				input.Default,
				input.Required,
			))
		}
		builder.WriteString("\n")
	}

	// Format Outputs
	if len(terraformModules.Root.Outputs) > 0 {
		builder.WriteString("### Outputs\n\n")
		builder.WriteString("| Name | Description |\n")
		builder.WriteString("|---|---|\n")
		for _, output := range terraformModules.Root.Outputs {
			builder.WriteString(fmt.Sprintf("| %s | %s |\n",
				output.Name,
				output.Description, // Consider cleaning potential newlines/markdown
			))
		}
		builder.WriteString("\n")
	}

	// Format Provider Dependencies
	if len(terraformModules.Root.ProviderDependencies) > 0 {
		builder.WriteString("### Provider Dependencies\n\n")
		builder.WriteString("| Name | Namespace | Source | Version |\n")
		builder.WriteString("|---|---|---|---|\n")
		for _, dep := range terraformModules.Root.ProviderDependencies {
			builder.WriteString(fmt.Sprintf("| %s | %s | %s | %s |\n",
				dep.Name,
				dep.Namespace,
				dep.Source,
				dep.Version,
			))
		}
		builder.WriteString("\n")
	}

	// Format Examples
	if len(terraformModules.Examples) > 0 {
		builder.WriteString("### Examples\n\n")
		for _, example := range terraformModules.Examples {
			builder.WriteString(fmt.Sprintf("#### %s\n\n", example.Name))
			// Optionally, include more details from example if needed, like inputs/outputs
			// For now, just listing the name.
			if example.Readme != "" {
				builder.WriteString("**Readme:**\n\n")
				// Append readme content, potentially needs markdown escaping/sanitization depending on source
				builder.WriteString(example.Readme)
				builder.WriteString("\n\n")
			}
		}
		builder.WriteString("\n")
	}

	content := builder.String()
	return content, nil
}

func getGitModuleDetailsHandler(ctx context.Context, request mcp.CallToolRequest, logger *log.Logger) (*mcp.CallToolResult, error) {
	repoURL, err := request.RequireString("repository_url")
	if err != nil {
		return nil, utils.LogAndReturnError(logger, "required input: repository_url is required", err)
	}

	ref := request.GetString("ref", "main")
	if ref == "" {
		ref = "main"
	}
	subdir := request.GetString("subdir", "")
	useGitClone := request.GetBool("use_git_clone", false)

	// If SSH URL, automatically use git clone
	if strings.HasPrefix(repoURL, "git@") {
		useGitClone = true
		logger.Debug("SSH URL detected, using git clone")
	}

	// Use git clone if requested or for SSH URLs
	if useGitClone {
		details, err := getModuleDetailsViaGitClone(repoURL, ref, subdir, logger)
		if err != nil {
			return nil, utils.LogAndReturnError(logger, "fetching module via git clone", err)
		}
		return mcp.NewToolResultText(details), nil
	}

	// Otherwise use API
	platform, owner, repo := parseGitURL(repoURL)
	if platform == "" {
		return nil, utils.LogAndReturnError(logger, fmt.Sprintf("unable to parse repository URL: %s", repoURL), nil)
	}

	// Only support GitHub
	if platform != "github" {
		return mcp.NewToolResultText("Only GitHub is supported for API access. Please use git clone for other platforms."), nil
	}

	// Get token from environment
	token := os.Getenv("GITHUB_TOKEN")

	details, err := getGitHubModuleDetails(owner, repo, ref, subdir, token, logger)

	if err != nil {
		return nil, utils.LogAndReturnError(logger, fmt.Sprintf("fetching module details from %s", platform), err)
	}

	return mcp.NewToolResultText(details), nil
}

func getModuleDetailsViaGitClone(repoURL, ref, subdir string, logger *log.Logger) (string, error) {
	// Create temporary directory
	tempDir, err := os.MkdirTemp("", "terraform-module-*")
	if err != nil {
		return "", fmt.Errorf("creating temp directory: %w", err)
	}
	defer os.RemoveAll(tempDir) // Clean up when done

	logger.Debugf("Cloning repository %s to %s", repoURL, tempDir)

	cmd := exec.Command("git", "clone", "--depth", "1", "--branch", ref, repoURL, tempDir)
	cmd.Env = append(os.Environ(),
		"GIT_SSH_COMMAND=ssh -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=/dev/null",
	)
	
	output, err := cmd.CombinedOutput()
	if err != nil {
		// If branch doesn't exist, try without --branch flag
		if strings.Contains(string(output), "Remote branch") && strings.Contains(string(output), "not found") {
			logger.Debug("Branch not found, trying to clone default branch")
			cmd = exec.Command("git", "clone", "--depth", "1", repoURL, tempDir)
			cmd.Env = append(os.Environ(),
				"GIT_SSH_COMMAND=ssh -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=/dev/null",
			)
			output, err = cmd.CombinedOutput()
			if err != nil {
				return "", fmt.Errorf("git clone failed: %w\nOutput: %s", err, string(output))
			}
			
			// Checkout the specific ref if it's not a branch
			if ref != "main" && ref != "master" {
				checkoutCmd := exec.Command("git", "checkout", ref)
				checkoutCmd.Dir = tempDir
				if output, err := checkoutCmd.CombinedOutput(); err != nil {
					logger.Warnf("Failed to checkout ref %s: %v\nOutput: %s", ref, err, string(output))
				}
			}
		} else {
			return "", fmt.Errorf("git clone failed: %w\nOutput: %s", err, string(output))
		}
	}

	modulePath := tempDir
	if subdir != "" {
		modulePath = filepath.Join(tempDir, subdir)
		if _, err := os.Stat(modulePath); os.IsNotExist(err) {
			return "", fmt.Errorf("subdirectory %s not found in repository", subdir)
		}
	}

	repoName := extractRepoName(repoURL)

	// Collect module details using existing functions
	var builder strings.Builder
	builder.WriteString(fmt.Sprintf("# Terraform Module: %s\n\n", repoName))
	if subdir != "" {
		builder.WriteString(fmt.Sprintf("**Subdirectory:** %s\n", subdir))
	}
	builder.WriteString(fmt.Sprintf("**Repository:** %s\n", repoURL))
	builder.WriteString(fmt.Sprintf("**Reference:** %s\n\n", ref))

	readmePath := utils.FindReadme(modulePath)
	if readmePath != "" {
		content, err := os.ReadFile(readmePath)
		if err == nil {
			builder.WriteString("## Description\n\n")
			builder.WriteString(string(content))
			builder.WriteString("\n\n")
		}
	} else {
		builder.WriteString("## Description\n\n*No README found*\n\n")
	}

	// Collect variables
	variables := utils.CollectVariables(modulePath)
	if len(variables) > 0 {
		builder.WriteString("## Input Variables\n\n")
		for _, v := range variables {
			builder.WriteString(fmt.Sprintf("### `%s`\n\n", v.Name))
			if v.Description != "" {
				builder.WriteString(fmt.Sprintf("**Description:** %s\n\n", v.Description))
			}
			if v.Type != "" {
				builder.WriteString(fmt.Sprintf("**Type:** `%s`\n\n", v.Type))
			}
			if v.Default != "" {
				builder.WriteString(fmt.Sprintf("**Default:** `%s`\n\n", v.Default))
			}
			if v.Required {
				builder.WriteString("**Required:** Yes\n\n")
			} else {
				builder.WriteString("**Required:** No\n\n")
			}
		}
	}

	// Collect outputs
	outputs := utils.CollectOutputs(modulePath)
	if len(outputs) > 0 {
		builder.WriteString("## Outputs\n\n")
		for _, o := range outputs {
			builder.WriteString(fmt.Sprintf("### `%s`\n\n", o.Name))
			if o.Description != "" {
				builder.WriteString(fmt.Sprintf("**Description:** %s\n\n", o.Description))
			}
			if o.Value != "" {
				builder.WriteString(fmt.Sprintf("**Value:** `%s`\n\n", o.Value))
			}
		}
	}

	// Collect resources
	resources := utils.CollectResources(modulePath)
	if len(resources) > 0 {
		builder.WriteString("## Resources\n\n")
		builder.WriteString("This module creates the following resources:\n\n")
		for _, r := range resources {
			builder.WriteString(fmt.Sprintf("- `%s` (%s)\n", r.Name, r.Type))
		}
		builder.WriteString("\n")
	}

	// Collect module calls
	modules := utils.CollectModuleCalls(modulePath)
	if len(modules) > 0 {
		builder.WriteString("## Module Dependencies\n\n")
		builder.WriteString("This module depends on the following modules:\n\n")
		for _, m := range modules {
			builder.WriteString(fmt.Sprintf("- `%s` (source: %s)\n", m.Name, m.Source))
		}
		builder.WriteString("\n")
	}

	// Look for examples
	examplesPath := filepath.Join(modulePath, "examples")
	if stat, err := os.Stat(examplesPath); err == nil && stat.IsDir() {
		builder.WriteString("## Examples\n\n")
		entries, _ := os.ReadDir(examplesPath)
		for _, entry := range entries {
			if entry.IsDir() {
				builder.WriteString(fmt.Sprintf("- `examples/%s/`\n", entry.Name()))
			}
		}
		builder.WriteString("\n")
	}

	// Module source examples
	builder.WriteString("## Usage\n\n")
	builder.WriteString("To use this module in your Terraform configuration:\n\n")
	
	// Generate proper source URL based on original URL format
	sourceURL := generateSourceURL(repoURL, subdir, ref)
	builder.WriteString("```hcl\nmodule \"example\" {\n")
	builder.WriteString(fmt.Sprintf("  source = \"%s\"\n", sourceURL))
	builder.WriteString("  \n  # Add your variable values here\n")
	builder.WriteString("}\n```\n")

	return builder.String(), nil
}

func extractRepoName(repoURL string) string {
	repoURL = strings.TrimSuffix(repoURL, ".git")
	
	if strings.HasPrefix(repoURL, "git@") {
		parts := strings.Split(repoURL, ":")
		if len(parts) == 2 {
			return parts[1]
		}
	}
	
	if strings.Contains(repoURL, "://") {
		parts := strings.Split(repoURL, "/")
		if len(parts) >= 2 {
			return strings.Join(parts[len(parts)-2:], "/")
		}
	}
	
	return filepath.Base(repoURL)
}

func generateSourceURL(repoURL, subdir, ref string) string {
	// Convert SSH URL to git:: format
	if strings.HasPrefix(repoURL, "git@") {
		repoURL = "git::ssh://" + strings.Replace(repoURL, ":", "/", 1)
	} else if !strings.HasPrefix(repoURL, "git::") {
		repoURL = "git::" + repoURL
	}
	
	if !strings.HasSuffix(repoURL, ".git") {
		repoURL += ".git"
	}
	
	if subdir != "" {
		repoURL += "//" + subdir
	}
	
	if ref != "" && ref != "main" && ref != "master" {
		repoURL += "?ref=" + ref
	}
	
	return repoURL
}

func parseGitURL(repoURL string) (platform, owner, repo string) {
	repoURL = strings.TrimSuffix(repoURL, ".git")

	if strings.HasPrefix(repoURL, "git@") {
		parts := strings.Split(repoURL, ":")
		if len(parts) == 2 {
			hostParts := strings.Split(parts[0], "@")
			if len(hostParts) == 2 {
				host := hostParts[1]
				pathParts := strings.Split(parts[1], "/")
				if len(pathParts) == 2 {
					owner = pathParts[0]
					repo = pathParts[1]
					if strings.Contains(host, "github") {
						platform = "github"
					} else if strings.Contains(host, "gitlab") {
						platform = "gitlab"
					} else if strings.Contains(host, "bitbucket") {
						platform = "bitbucket"
					}
				}
			}
		}
		return
	}

	if strings.HasPrefix(repoURL, "https://") || strings.HasPrefix(repoURL, "http://") {
		repoURL = strings.TrimPrefix(repoURL, "https://")
		repoURL = strings.TrimPrefix(repoURL, "http://")
		
		parts := strings.Split(repoURL, "/")
		if len(parts) >= 3 {
			host := parts[0]
			owner = parts[1]
			repo = parts[2]
			
			if strings.Contains(host, "github") {
				platform = "github"
			} else if strings.Contains(host, "gitlab") {
				platform = "gitlab"
			} else if strings.Contains(host, "bitbucket") {
				platform = "bitbucket"
			}
		}
	}

	return
}

func getGitHubModuleDetails(owner, repo, ref, subdir string, token string, logger *log.Logger) (string, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	
	// Build path prefix for API calls
	pathPrefix := ""
	if subdir != "" {
		pathPrefix = subdir + "/"
	}

	var builder strings.Builder
	builder.WriteString(fmt.Sprintf("# Terraform Module: %s/%s\n\n", owner, repo))
	if subdir != "" {
		builder.WriteString(fmt.Sprintf("Subdirectory: %s\n", subdir))
	}
	builder.WriteString(fmt.Sprintf("Repository: https://github.com/%s/%s\n", owner, repo))
	builder.WriteString(fmt.Sprintf("Reference: %s\n\n", ref))

	// Fetch README
	readme, err := fetchGitHubFile(client, owner, repo, ref, pathPrefix+"README.md", token, logger)
	if err == nil && readme != "" {
		builder.WriteString("## Description\n\n")
		builder.WriteString(readme)
		builder.WriteString("\n\n")
	} else {
		builder.WriteString("## Description\n\n*No README found*\n\n")
	}

	// Fetch variables.tf
	variables, err := fetchGitHubFile(client, owner, repo, ref, pathPrefix+"variables.tf", token, logger)
	if err == nil && variables != "" {
		builder.WriteString("## Input Variables\n\n")
		builder.WriteString("```hcl\n")
		builder.WriteString(variables)
		builder.WriteString("\n```\n\n")
	}

	// Fetch outputs.tf
	outputs, err := fetchGitHubFile(client, owner, repo, ref, pathPrefix+"outputs.tf", token, logger)
	if err == nil && outputs != "" {
		builder.WriteString("## Outputs\n\n")
		builder.WriteString("```hcl\n")
		builder.WriteString(outputs)
		builder.WriteString("\n```\n\n")
	}

	// Fetch main.tf
	main, err := fetchGitHubFile(client, owner, repo, ref, pathPrefix+"main.tf", token, logger)
	if err == nil && main != "" {
		resourceCount := strings.Count(main, "resource \"")
		moduleCount := strings.Count(main, "module \"")
		
		if resourceCount > 0 || moduleCount > 0 {
			builder.WriteString("## Module Structure\n\n")
			if resourceCount > 0 {
				builder.WriteString(fmt.Sprintf("- **Resources:** %d resource(s) defined\n", resourceCount))
			}
			if moduleCount > 0 {
				builder.WriteString(fmt.Sprintf("- **Module calls:** %d module(s) referenced\n", moduleCount))
			}
			builder.WriteString("\n")
		}
	}

	// Fetch versions.tf if exists
	versions, err := fetchGitHubFile(client, owner, repo, ref, pathPrefix+"versions.tf", token, logger)
	if err == nil && versions != "" {
		builder.WriteString("## Version Requirements\n\n")
		builder.WriteString("```hcl\n")
		builder.WriteString(versions)
		builder.WriteString("\n```\n\n")
	}

	// Check for examples directory
	examplesPath := pathPrefix + "examples"
	examples, err := fetchGitHubDirectory(client, owner, repo, ref, examplesPath, token, logger)
	if err == nil && len(examples) > 0 {
		builder.WriteString("## Examples\n\n")
		builder.WriteString("The following examples are available:\n\n")
		for _, example := range examples {
			if example.Type == "dir" {
				builder.WriteString(fmt.Sprintf("- `%s/`\n", example.Path))
			}
		}
		builder.WriteString("\n")
	}

	// Module source examples
	builder.WriteString("## Usage\n\n")
	builder.WriteString("To use this module in your Terraform configuration:\n\n")
	builder.WriteString("```hcl\nmodule \"example\" {\n")
	if subdir != "" {
		builder.WriteString(fmt.Sprintf("  source = \"git::https://github.com/%s/%s.git//%s?ref=%s\"\n", owner, repo, subdir, ref))
	} else {
		builder.WriteString(fmt.Sprintf("  source = \"git::https://github.com/%s/%s.git?ref=%s\"\n", owner, repo, ref))
	}
	builder.WriteString("  \n  # Add your variable values here\n")
	builder.WriteString("}\n```\n\n")

	// SSH URL version
	builder.WriteString("For SSH access:\n\n")
	builder.WriteString("```hcl\nmodule \"example\" {\n")
	if subdir != "" {
		builder.WriteString(fmt.Sprintf("  source = \"git::ssh://git@github.com/%s/%s.git//%s?ref=%s\"\n", owner, repo, subdir, ref))
	} else {
		builder.WriteString(fmt.Sprintf("  source = \"git::ssh://git@github.com/%s/%s.git?ref=%s\"\n", owner, repo, ref))
	}
	builder.WriteString("  \n  # Add your variable values here\n")
	builder.WriteString("}\n```\n")

	return builder.String(), nil
}

func fetchGitHubFile(client *http.Client, owner, repo, ref, path, token string, logger *log.Logger) (string, error) {
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/contents/%s?ref=%s", owner, repo, path, ref)
	
	req, err := http.NewRequest("GET", apiURL, nil)
	if err != nil {
		return "", err
	}

	req.Header.Set("Accept", "application/vnd.github.v3+json")
	if token != "" {
		req.Header.Set("Authorization", fmt.Sprintf("token %s", token))
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return "", fmt.Errorf("file not found")
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}

	var fileData struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&fileData); err != nil {
		return "", err
	}

	if fileData.Encoding == "base64" {
		decoded, err := base64.StdEncoding.DecodeString(fileData.Content)
		if err != nil {
			return "", err
		}
		return string(decoded), nil
	}

	return fileData.Content, nil
}

type GitHubContent struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Type string `json:"type"` // "file" or "dir"
}

func fetchGitHubDirectory(client *http.Client, owner, repo, ref, path, token string, logger *log.Logger) ([]GitHubContent, error) {
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/contents/%s?ref=%s", owner, repo, path, ref)
	
	req, err := http.NewRequest("GET", apiURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Accept", "application/vnd.github.v3+json")
	if token != "" {
		req.Header.Set("Authorization", fmt.Sprintf("token %s", token))
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("directory not found")
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}

	var contents []GitHubContent
	if err := json.NewDecoder(resp.Body).Decode(&contents); err != nil {
		return nil, err
	}

	return contents, nil
}

func getLocalModuleDetailsHandler(ctx context.Context, request mcp.CallToolRequest, logger *log.Logger) (*mcp.CallToolResult, error) {
	modulePath, err := request.RequireString("module_path")
	if err != nil {
		return nil, utils.LogAndReturnError(logger, "required input: module_path is required", err)
	}

	// Expand home directory if needed
	if strings.HasPrefix(modulePath, "~") {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return nil, utils.LogAndReturnError(logger, "expanding home directory", err)
		}
		modulePath = filepath.Join(homeDir, modulePath[1:])
	}

	// Convert to absolute path
	absPath, err := filepath.Abs(modulePath)
	if err != nil {
		return nil, utils.LogAndReturnError(logger, "resolving absolute path", err)
	}

	// Check if path exists and is a directory
	stat, err := os.Stat(absPath)
	if os.IsNotExist(err) {
		return nil, utils.LogAndReturnError(logger, fmt.Sprintf("module path does not exist: %s", absPath), err)
	}
	if !stat.IsDir() {
		return nil, utils.LogAndReturnError(logger, fmt.Sprintf("module path is not a directory: %s", absPath), nil)
	}

	// Check if it's a valid Terraform module
	if !utils.IsModuleDir(absPath) {
		return nil, utils.LogAndReturnError(logger, fmt.Sprintf("no Terraform files (.tf) found in: %s", absPath), nil)
	}

	// Collect module details
	details, err := collectModuleDetails(absPath, logger)
	if err != nil {
		return nil, utils.LogAndReturnError(logger, "collecting module details", err)
	}

	return mcp.NewToolResultText(details), nil
}

func collectModuleDetails(modulePath string, logger *log.Logger) (string, error) {
	var builder strings.Builder
	moduleName := filepath.Base(modulePath)

	builder.WriteString(fmt.Sprintf("# Terraform Module: %s\n\n", moduleName))
	builder.WriteString(fmt.Sprintf("**Path:** %s\n\n", modulePath))

	// Read README if exists
	readmePath := utils.FindReadme(modulePath)
	if readmePath != "" {
		content, err := os.ReadFile(readmePath)
		if err == nil {
			builder.WriteString("## Description\n\n")
			builder.WriteString(string(content))
			builder.WriteString("\n\n")
		}
	} else {
		builder.WriteString("## Description\n\n*No README found*\n\n")
	}

	// Collect variables
	variables := utils.CollectVariables(modulePath)
	if len(variables) > 0 {
		builder.WriteString("## Input Variables\n\n")
		for _, v := range variables {
			builder.WriteString(fmt.Sprintf("### `%s`\n\n", v.Name))
			if v.Description != "" {
				builder.WriteString(fmt.Sprintf("**Description:** %s\n\n", v.Description))
			}
			if v.Type != "" {
				builder.WriteString(fmt.Sprintf("**Type:** `%s`\n\n", v.Type))
			}
			if v.Default != "" {
				builder.WriteString(fmt.Sprintf("**Default:** `%s`\n\n", v.Default))
			}
			if v.Required {
				builder.WriteString("**Required:** Yes\n\n")
			} else {
				builder.WriteString("**Required:** No\n\n")
			}
		}
	}

	// Collect outputs
	outputs := utils.CollectOutputs(modulePath)
	if len(outputs) > 0 {
		builder.WriteString("## Outputs\n\n")
		for _, o := range outputs {
			builder.WriteString(fmt.Sprintf("### `%s`\n\n", o.Name))
			if o.Description != "" {
				builder.WriteString(fmt.Sprintf("**Description:** %s\n\n", o.Description))
			}
			if o.Value != "" {
				builder.WriteString(fmt.Sprintf("**Value:** `%s`\n\n", o.Value))
			}
		}
	}

	// Collect resources
	resources := utils.CollectResources(modulePath)
	if len(resources) > 0 {
		builder.WriteString("## Resources\n\n")
		builder.WriteString("This module creates the following resources:\n\n")
		for _, r := range resources {
			builder.WriteString(fmt.Sprintf("- `%s` (%s)\n", r.Name, r.Type))
		}
		builder.WriteString("\n")
	}

	// Collect module calls
	modules := utils.CollectModuleCalls(modulePath)
	if len(modules) > 0 {
		builder.WriteString("## Module Dependencies\n\n")
		builder.WriteString("This module depends on the following modules:\n\n")
		for _, m := range modules {
			builder.WriteString(fmt.Sprintf("- `%s` (source: %s)\n", m.Name, m.Source))
		}
		builder.WriteString("\n")
	}

	// Look for examples
	examplesPath := filepath.Join(modulePath, "examples")
	if stat, err := os.Stat(examplesPath); err == nil && stat.IsDir() {
		builder.WriteString("## Examples\n\n")
		entries, _ := os.ReadDir(examplesPath)
		for _, entry := range entries {
			if entry.IsDir() {
				builder.WriteString(fmt.Sprintf("- `examples/%s/`\n", entry.Name()))
			}
		}
		builder.WriteString("\n")
	}

	return builder.String(), nil
}
