// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-mcp-server/pkg/client"
	"github.com/hashicorp/terraform-mcp-server/pkg/utils"
	log "github.com/sirupsen/logrus"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func SearchModules(logger *log.Logger) server.ServerTool {
	return server.ServerTool{
		Tool: mcp.NewTool("search_modules",
			mcp.WithDescription(`Search for Terraform modules across Registry, Local filesystem, or GitHub repositories.

Source Auto-Detection based on query format:
- Local: Paths starting with /, ./, ~/ (e.g., "/path/to/modules", "./modules", "~/terraform")
- Git: Queries with github prefix (e.g., "github:terraform vpc")
- Registry: All other queries (default)

Examples:
- Registry: query="aws vpc"
- Local: query="/path/to/modules" or query="./terraform/modules"
- Git: query="github:terraform vpc" or query="github:org:hashicorp terraform"

GitHub query syntax:
- Basic: "github:search-term"
- With org: "github:org:hashicorp search-term"
- With topic: "github:topic:terraform-module search-term"`),
			mcp.WithTitleAnnotation("Search Terraform modules across Registry, Local, and GitHub sources"),
			mcp.WithOpenWorldHintAnnotation(true),
			mcp.WithReadOnlyHintAnnotation(true),
			mcp.WithDestructiveHintAnnotation(false),
			mcp.WithString("query",
				mcp.Required(),
				mcp.Description("Search query (path for local, 'github:' prefixed for GitHub, or plain text for registry)"),
			),
			mcp.WithNumber("offset",
				mcp.Description("Offset for pagination (Registry only)"),
				mcp.Min(0),
				mcp.DefaultNumber(0),
			),
		),
		Handler: func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return searchModulesHandler(ctx, request, logger)
		},
	}
}

type parsedQuery struct {
	source string
	params map[string]interface{}
}

func parseSearchQuery(query string) parsedQuery {
	if strings.HasPrefix(query, "/") || 
	   strings.HasPrefix(query, "./") || 
	   strings.HasPrefix(query, "~/") {
		basePath := query
		namePattern := "*"
		
		if strings.Contains(query, "*") {
			basePath = filepath.Dir(query)
			namePattern = filepath.Base(query)
		}
		
		return parsedQuery{
			source: "local",
			params: map[string]interface{}{
				"base_path":    basePath,
				"name_pattern": namePattern,
				"recursive":    true,
			},
		}
	}
	
	if strings.HasPrefix(query, "github:") {
		return parseGitQuery(query)
	}
	
	return parsedQuery{
		source: "registry",
		params: map[string]interface{}{
			"module_query": query,
		},
	}
}

func parseGitQuery(query string) parsedQuery {
	parts := strings.SplitN(query, ":", 2)
	if len(parts) < 2 {
		return parsedQuery{source: "registry", params: map[string]interface{}{"module_query": query}}
	}
	
	platform := parts[0]
	searchPart := parts[1]
	
	// Only support GitHub
	if platform != "github" {
		return parsedQuery{source: "registry", params: map[string]interface{}{"module_query": query}}
	}
	
	params := map[string]interface{}{
		"platform": platform,
		"query":    searchPart,
	}
	
	if strings.Contains(searchPart, "org:") {
		re := regexp.MustCompile(`org:([^\s]+)`)
		if matches := re.FindStringSubmatch(searchPart); len(matches) > 1 {
			params["organization"] = matches[1]
			searchPart = re.ReplaceAllString(searchPart, "")
			params["query"] = strings.TrimSpace(searchPart)
		}
	}
	
	if strings.Contains(searchPart, "topic:") {
		re := regexp.MustCompile(`topic:([^\s]+)`)
		if matches := re.FindStringSubmatch(searchPart); len(matches) > 1 {
			params["topic"] = matches[1]
			searchPart = re.ReplaceAllString(searchPart, "")
			params["query"] = strings.TrimSpace(searchPart)
		}
	}
	
	return parsedQuery{
		source: "git",
		params: params,
	}
}

func searchModulesHandler(ctx context.Context, request mcp.CallToolRequest, logger *log.Logger) (*mcp.CallToolResult, error) {
	query, err := request.RequireString("query")
	if err != nil {
		return nil, utils.LogAndReturnError(logger, "required input: query is required", err)
	}
	
	parsed := parseSearchQuery(query)
	
	newRequest := mcp.CallToolRequest{}
	newRequest.Params.Arguments = parsed.params
	
	if parsed.source == "registry" {
		newRequest.Params.Arguments.(map[string]interface{})["current_offset"] = request.GetInt("offset", 0)
	}
	
	switch parsed.source {
	case "registry":
		return getSearchModulesHandler(ctx, newRequest, logger)
	case "local":
		return searchLocalModulesHandler(ctx, newRequest, logger)
	case "git":
		return searchGitModulesHandler(ctx, newRequest, logger)
	default:
		return nil, utils.LogAndReturnError(logger, fmt.Sprintf("unsupported source: %s", parsed.source), nil)
	}
}

func getSearchModulesHandler(ctx context.Context, request mcp.CallToolRequest, logger *log.Logger) (*mcp.CallToolResult, error) {
	moduleQuery, err := request.RequireString("module_query")
	if err != nil {
		return nil, utils.LogAndReturnError(logger, "required input: module_query is required", err)
	}
	moduleQuery = strings.ToLower(moduleQuery)
	currentOffsetValue := request.GetInt("current_offset", 0)

	// Get a simple http client to access the public Terraform registry from context
	httpClient, err := client.GetHttpClientFromContext(ctx, logger)
	if err != nil {
		logger.WithError(err).Error("failed to get http client for public Terraform registry")
		return mcp.NewToolResultError(fmt.Sprintf("failed to get http client for public Terraform registry: %v", err)), nil
	}

	var modulesData, errMsg string
	response, err := sendSearchModulesCall(httpClient, moduleQuery, currentOffsetValue, logger)
	if err != nil {
		return nil, utils.LogAndReturnError(logger, fmt.Sprintf("finding module(s): none found for moduleName: %s", moduleQuery), err)
	} else {
		modulesData, err = unmarshalTerraformModules(response, moduleQuery, logger)
		if err != nil {
			return nil, utils.LogAndReturnError(logger, fmt.Sprintf("unmarshalling modules for moduleName: %s", moduleQuery), err)
		}
	}

	if modulesData == "" {
		errMsg = fmt.Sprintf("getting module(s), none found! query used: %s; error: %s", moduleQuery, errMsg)
		return nil, utils.LogAndReturnError(logger, errMsg, nil)
	}
	return mcp.NewToolResultText(modulesData), nil
}

func sendSearchModulesCall(providerClient *http.Client, moduleQuery string, currentOffset int, logger *log.Logger) ([]byte, error) {
	uri := "modules"
	if moduleQuery != "" {
		uri = fmt.Sprintf("%s/search?q='%s'&offset=%v", uri, url.PathEscape(moduleQuery), currentOffset)
	} else {
		uri = fmt.Sprintf("%s?offset=%v", uri, currentOffset)
	}

	response, err := client.SendRegistryCall(providerClient, "GET", uri, logger)
	if err != nil {
		// We shouldn't log the error here because we might hit a namespace that doesn't exist, it's better to let the caller handle it.
		return nil, fmt.Errorf("getting module(s) for: %v, call error: %v", moduleQuery, err)
	}

	// Return the filtered JSON as a string
	return response, nil
}

func unmarshalTerraformModules(response []byte, moduleQuery string, logger *log.Logger) (string, error) {
	// Get the list of modules
	var terraformModules client.TerraformModules
	err := json.Unmarshal(response, &terraformModules)
	if err != nil {
		return "", utils.LogAndReturnError(logger, "unmarshalling modules", err)
	}

	if len(terraformModules.Data) == 0 {
		return "", utils.LogAndReturnError(logger, fmt.Sprintf("no modules found for query: %s", moduleQuery), nil)
	}

	// Sort by most downloaded
	sort.Slice(terraformModules.Data, func(i, j int) bool {
		return terraformModules.Data[i].Downloads > terraformModules.Data[j].Downloads
	})

	var builder strings.Builder
	builder.WriteString(fmt.Sprintf("Available Terraform Modules (top matches) for %s\n\n Each result includes:\n", moduleQuery))
	builder.WriteString("- module_id: The module ID (format: namespace/name/provider-name/module-version)\n")
	builder.WriteString("- Name: The name of the module\n")
	builder.WriteString("- Description: A short description of the module\n")
	builder.WriteString("- Downloads: The total number of times the module has been downloaded\n")
	builder.WriteString("- Verified: Verification status of the module\n")
	builder.WriteString("- Published: The date and time when the module was published\n")
	builder.WriteString("\n\n---\n\n")
	for _, module := range terraformModules.Data {
		builder.WriteString(fmt.Sprintf("- module_id: %s\n", module.ID))
		builder.WriteString(fmt.Sprintf("- Name: %s\n", module.Name))
		builder.WriteString(fmt.Sprintf("- Description: %s\n", module.Description))
		builder.WriteString(fmt.Sprintf("- Downloads: %d\n", module.Downloads))
		builder.WriteString(fmt.Sprintf("- Verified: %t\n", module.Verified))
		builder.WriteString(fmt.Sprintf("- Published: %s\n", module.PublishedAt))
		builder.WriteString("---\n\n")
	}
	return builder.String(), nil
}

func searchLocalModulesHandler(ctx context.Context, request mcp.CallToolRequest, logger *log.Logger) (*mcp.CallToolResult, error) {
	basePath, err := request.RequireString("base_path")
	if err != nil {
		return nil, utils.LogAndReturnError(logger, "required input: base_path is required", err)
	}

	if strings.HasPrefix(basePath, "~") {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return nil, utils.LogAndReturnError(logger, "expanding home directory", err)
		}
		basePath = filepath.Join(homeDir, basePath[1:])
	}

	absPath, err := filepath.Abs(basePath)
	if err != nil {
		return nil, utils.LogAndReturnError(logger, "resolving absolute path", err)
	}

	if _, err := os.Stat(absPath); os.IsNotExist(err) {
		return nil, utils.LogAndReturnError(logger, fmt.Sprintf("path does not exist: %s", absPath), err)
	}

	namePattern := request.GetString("name_pattern", "*")
	recursive := request.GetBool("recursive", true)

	modules, err := findLocalModules(absPath, namePattern, recursive, logger)
	if err != nil {
		return nil, utils.LogAndReturnError(logger, "searching for local modules", err)
	}

	if len(modules) == 0 {
		return mcp.NewToolResultText("No Terraform modules found in the specified path"), nil
	}

	var builder strings.Builder
	builder.WriteString(fmt.Sprintf("Found %d Terraform module(s) in %s\n\n", len(modules), absPath))
	builder.WriteString("Each result includes:\n")
	builder.WriteString("- Path: The absolute path to the module\n")
	builder.WriteString("- Name: The module directory name\n")
	builder.WriteString("- Description: Module description (if available)\n")
	builder.WriteString("- Has README: Whether a README file exists\n")
	builder.WriteString("- Has main.tf: Whether main.tf exists\n")
	builder.WriteString("- Variables: Number of input variables\n")
	builder.WriteString("- Outputs: Number of outputs\n")
	builder.WriteString("\n---\n\n")

	for _, module := range modules {
		builder.WriteString(fmt.Sprintf("- **Path:** %s\n", module.Path))
		builder.WriteString(fmt.Sprintf("- **Name:** %s\n", module.Name))
		if module.Description != "" {
			builder.WriteString(fmt.Sprintf("- **Description:** %s\n", module.Description))
		}
		builder.WriteString(fmt.Sprintf("- **Has README:** %t\n", module.HasReadme))
		builder.WriteString(fmt.Sprintf("- **Has main.tf:** %t\n", module.HasMain))
		builder.WriteString(fmt.Sprintf("- **Variables:** %d\n", module.Variables))
		builder.WriteString(fmt.Sprintf("- **Outputs:** %d\n", module.Outputs))
		builder.WriteString("---\n\n")
	}

	return mcp.NewToolResultText(builder.String()), nil
}

type LocalModule struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version"`
	HasReadme   bool   `json:"has_readme"`
	HasMain     bool   `json:"has_main"`
	Variables   int    `json:"variables_count"`
	Outputs     int    `json:"outputs_count"`
}

func findLocalModules(basePath, namePattern string, recursive bool, logger *log.Logger) ([]LocalModule, error) {
	var modules []LocalModule

	walkFunc := func(path string, d os.DirEntry, err error) error {
		if err != nil {
			logger.WithError(err).Warnf("error accessing path %s", path)
			return nil // Continue walking
		}

		if d.IsDir() {
			name := d.Name()
			if strings.HasPrefix(name, ".") || name == "terraform.tfstate.d" {
				return filepath.SkipDir
			}

			if utils.IsModuleDir(path) {
				matched, _ := filepath.Match(namePattern, name)
				if matched || namePattern == "*" {
					module := analyzeModule(path)
					modules = append(modules, module)
				}

				if !recursive {
					return filepath.SkipDir
				}
			}
		}

		return nil
	}

	if recursive {
		err := filepath.WalkDir(basePath, walkFunc)
		if err != nil {
			return nil, err
		}
	} else {
		// Non-recursive: only check immediate subdirectories
		entries, err := os.ReadDir(basePath)
		if err != nil {
			return nil, err
		}

		for _, entry := range entries {
			if entry.IsDir() {
				dirPath := filepath.Join(basePath, entry.Name())
				if utils.IsModuleDir(dirPath) {
					matched, _ := filepath.Match(namePattern, entry.Name())
					if matched || namePattern == "*" {
						module := analyzeModule(dirPath)
						modules = append(modules, module)
					}
				}
			}
		}
	}

	return modules, nil
}

func analyzeModule(path string) LocalModule {
	module := LocalModule{
		Path: path,
		Name: filepath.Base(path),
	}

	entries, _ := os.ReadDir(path)
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() {
			switch {
			case name == "main.tf":
				module.HasMain = true
			case name == "README.md" || name == "readme.md":
				module.HasReadme = true
				content, _ := os.ReadFile(filepath.Join(path, name))
				lines := strings.Split(string(content), "\n")
				for _, line := range lines {
					line = strings.TrimSpace(line)
					if line != "" && !strings.HasPrefix(line, "#") {
						module.Description = line
						if len(module.Description) > 100 {
							module.Description = module.Description[:100] + "..."
						}
						break
					}
				}
			case name == "variables.tf":
				variables := utils.CollectVariables(path)
				module.Variables = len(variables)
			case name == "outputs.tf":
				outputs := utils.CollectOutputs(path)
				module.Outputs = len(outputs)
			}
		}
	}

	return module
}

func searchGitModulesHandler(ctx context.Context, request mcp.CallToolRequest, logger *log.Logger) (*mcp.CallToolResult, error) {
	platform, err := request.RequireString("platform")
	if err != nil {
		return nil, utils.LogAndReturnError(logger, "required input: platform is required", err)
	}

	platform = strings.ToLower(platform)
	if platform != "github" {
		return nil, utils.LogAndReturnError(logger, "platform must be github", nil)
	}

	query := request.GetString("query", "")
	organization := request.GetString("organization", "")
	topic := request.GetString("topic", "")

	// Get token from environment
	token := os.Getenv("GITHUB_TOKEN")

	modules, err := searchGitHubModules(query, organization, topic, token, logger)

	if err != nil {
		return nil, utils.LogAndReturnError(logger, fmt.Sprintf("searching %s repositories", platform), err)
	}

	if len(modules) == 0 {
		return mcp.NewToolResultText(fmt.Sprintf("No Terraform modules found on %s with the given criteria", platform)), nil
	}

	// Format results
	var builder strings.Builder
	builder.WriteString(fmt.Sprintf("Found %d potential Terraform module(s) on %s\n\n", len(modules), platform))
	builder.WriteString("Each result includes:\n")
	builder.WriteString("- Name: Repository name\n")
	builder.WriteString("- Full Name: Organization/Repository\n")
	builder.WriteString("- Description: Repository description\n")
	builder.WriteString("- URL: Web URL for the repository\n")
	builder.WriteString("- Clone URL: HTTPS clone URL\n")
	builder.WriteString("- SSH URL: SSH clone URL\n")
	builder.WriteString("- Private: Whether the repository is private\n")
	builder.WriteString("- Stars: Number of stars\n")
	builder.WriteString("- Updated: Last update time\n")
	builder.WriteString("- Topics: Repository topics/tags\n")
	builder.WriteString("\n---\n\n")

	for _, module := range modules {
		builder.WriteString(fmt.Sprintf("- Name: %s\n", module.Name))
		builder.WriteString(fmt.Sprintf("- Full Name: %s\n", module.FullName))
		if module.Description != "" {
			builder.WriteString(fmt.Sprintf("- Description: %s\n", module.Description))
		}
		builder.WriteString(fmt.Sprintf("- URL: %s\n", module.URL))
		builder.WriteString(fmt.Sprintf("- Clone URL: %s\n", module.CloneURL))
		builder.WriteString(fmt.Sprintf("- SSH URL: %s\n", module.SSHURL))
		builder.WriteString(fmt.Sprintf("- Private: %t\n", module.Private))
		builder.WriteString(fmt.Sprintf("- Stars: %d\n", module.Stars))
		builder.WriteString(fmt.Sprintf("- Updated: %s\n", module.UpdatedAt.Format("2006-01-02")))
		if len(module.Topics) > 0 {
			builder.WriteString(fmt.Sprintf("- Topics: %s\n", strings.Join(module.Topics, ", ")))
		}
		builder.WriteString("\nTerraform Module Source:\n")
		builder.WriteString(fmt.Sprintf("```hcl\nmodule \"example\" {\n  source = \"git::%s\"\n}\n```\n", module.CloneURL))
		builder.WriteString("---\n\n")
	}

	return mcp.NewToolResultText(builder.String()), nil
}

// GitModule represents a Terraform module in a Git repository
type GitModule struct {
	Name        string    `json:"name"`
	FullName    string    `json:"full_name"`
	Description string    `json:"description"`
	URL         string    `json:"html_url"`
	CloneURL    string    `json:"clone_url"`
	SSHURL      string    `json:"ssh_url"`
	Private     bool      `json:"private"`
	Stars       int       `json:"stargazers_count"`
	UpdatedAt   time.Time `json:"updated_at"`
	HasTFFiles  bool      `json:"has_tf_files"`
	Topics      []string  `json:"topics"`
}

func searchGitHubModules(query, organization, topic, token string, logger *log.Logger) ([]GitModule, error) {
	searchQuery := buildGitHubSearchQuery(query, organization, topic)
	
	apiURL := fmt.Sprintf("https://api.github.com/search/repositories?q=%s&sort=stars&order=desc&per_page=30",
		url.QueryEscape(searchQuery))

	logger.Debugf("GitHub API URL: %s", apiURL)

	req, err := http.NewRequest("GET", apiURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Accept", "application/vnd.github.v3+json")
	if token != "" {
		req.Header.Set("Authorization", fmt.Sprintf("token %s", token))
	}

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("GitHub API authentication failed. Please provide a valid token for private repositories")
		}
		if resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("GitHub API rate limit exceeded. Please provide a token or wait before retrying")
		}
		return nil, fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}

	var searchResult struct {
		Items []struct {
			Name            string    `json:"name"`
			FullName        string    `json:"full_name"`
			Description     string    `json:"description"`
			HTMLURL         string    `json:"html_url"`
			CloneURL        string    `json:"clone_url"`
			SSHURL          string    `json:"ssh_url"`
			Private         bool      `json:"private"`
			StargazersCount int       `json:"stargazers_count"`
			UpdatedAt       time.Time `json:"updated_at"`
			Topics          []string  `json:"topics"`
		} `json:"items"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&searchResult); err != nil {
		return nil, err
	}

	var modules []GitModule
	for _, item := range searchResult.Items {
		module := GitModule{
			Name:        item.Name,
			FullName:    item.FullName,
			Description: item.Description,
			URL:         item.HTMLURL,
			CloneURL:    item.CloneURL,
			SSHURL:      item.SSHURL,
			Private:     item.Private,
			Stars:       item.StargazersCount,
			UpdatedAt:   item.UpdatedAt,
			Topics:      item.Topics,
			HasTFFiles:  true, // Assumed based on search query
		}
		modules = append(modules, module)
	}

	return modules, nil
}

func buildGitHubSearchQuery(query, organization, topic string) string {
	var parts []string

	if query == "" {
		parts = append(parts, "(terraform OR tf) AND (module OR modules)")
	} else {
		parts = append(parts, query)
	}

	if organization != "" {
		parts = append(parts, fmt.Sprintf("org:%s", organization))
	}

	if topic != "" {
		parts = append(parts, fmt.Sprintf("topic:%s", topic))
	} else {
		parts = append(parts, "(topic:terraform OR topic:terraform-module OR topic:terraform-modules)")
	}

	parts = append(parts, "language:HCL")

	return strings.Join(parts, " ")
}
