// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package tools

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseSearchQuery(t *testing.T) {
	tests := []struct {
		name           string
		query          string
		expectedSource string
		checkParams    func(t *testing.T, params map[string]interface{})
	}{
		{
			name:           "Registry query",
			query:          "aws vpc",
			expectedSource: "registry",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "aws vpc", params["module_query"])
			},
		},
		{
			name:           "Local absolute path",
			query:          "/path/to/modules",
			expectedSource: "local",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "/path/to/modules", params["base_path"])
				assert.Equal(t, "*", params["name_pattern"])
			},
		},
		{
			name:           "Local relative path",
			query:          "./terraform/modules",
			expectedSource: "local",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "./terraform/modules", params["base_path"])
			},
		},
		{
			name:           "Local home path",
			query:          "~/modules",
			expectedSource: "local",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "~/modules", params["base_path"])
			},
		},
		{
			name:           "Local with wildcard",
			query:          "/path/to/modules/*vpc*",
			expectedSource: "local",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "/path/to/modules", params["base_path"])
				assert.Equal(t, "*vpc*", params["name_pattern"])
			},
		},
		{
			name:           "GitHub basic search",
			query:          "github:terraform vpc",
			expectedSource: "git",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "github", params["platform"])
				assert.Equal(t, "terraform vpc", params["query"])
			},
		},
		{
			name:           "GitHub with organization",
			query:          "github:org:hashicorp terraform",
			expectedSource: "git",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "github", params["platform"])
				assert.Equal(t, "hashicorp", params["organization"])
				assert.Equal(t, "terraform", params["query"])
			},
		},
		{
			name:           "GitHub with topic",
			query:          "github:topic:terraform-module vpc",
			expectedSource: "git",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "github", params["platform"])
				assert.Equal(t, "terraform-module", params["topic"])
				assert.Equal(t, "vpc", params["query"])
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseSearchQuery(tt.query)
			assert.Equal(t, tt.expectedSource, result.source)
			if tt.checkParams != nil {
				tt.checkParams(t, result.params)
			}
		})
	}
}

func TestParseModuleIdentifier(t *testing.T) {
	tests := []struct {
		name           string
		module         string
		expectedSource string
		checkParams    func(t *testing.T, params map[string]interface{})
	}{
		{
			name:           "Registry module ID",
			module:         "terraform-aws-modules/vpc/aws/5.0.0",
			expectedSource: "registry",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "terraform-aws-modules/vpc/aws/5.0.0", params["module_id"])
			},
		},
		{
			name:           "Local absolute path",
			module:         "/path/to/module",
			expectedSource: "local",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "/path/to/module", params["module_path"])
			},
		},
		{
			name:           "Local relative path",
			module:         "./modules/vpc",
			expectedSource: "local",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "./modules/vpc", params["module_path"])
			},
		},
		{
			name:           "Local home path",
			module:         "~/terraform/modules/vpc",
			expectedSource: "local",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "~/terraform/modules/vpc", params["module_path"])
			},
		},
		{
			name:           "Git HTTPS URL",
			module:         "https://github.com/org/repo",
			expectedSource: "git",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "https://github.com/org/repo", params["repository_url"])
			},
		},
		{
			name:           "Git SSH URL",
			module:         "git@github.com:org/repo.git",
			expectedSource: "git",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "git@github.com:org/repo.git", params["repository_url"])
				assert.Equal(t, true, params["use_git_clone"])
			},
		},
		{
			name:           "Git Terraform format with subdir and ref",
			module:         "git::https://github.com/org/repo.git//subdir?ref=v1.0",
			expectedSource: "git",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "https://github.com/org/repo", params["repository_url"])
				assert.Equal(t, "subdir", params["subdir"])
				assert.Equal(t, "v1.0", params["ref"])
			},
		},
		{
			name:           "Git short format",
			module:         "github.com/org/repo",
			expectedSource: "git",
			checkParams: func(t *testing.T, params map[string]interface{}) {
				assert.Equal(t, "https://github.com/org/repo", params["repository_url"])
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseModuleIdentifier(tt.module)
			assert.Equal(t, tt.expectedSource, result.source)
			if tt.checkParams != nil {
				tt.checkParams(t, result.params)
			}
		})
	}
}
