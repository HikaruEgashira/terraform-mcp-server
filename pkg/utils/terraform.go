// Copyright (c) HashiCorp, Inc.

package utils

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type Variable struct {
	Name        string
	Type        string
	Description string
	Default     string
	Required    bool
}

type Output struct {
	Name        string
	Description string
	Value       string
}

type Resource struct {
	Type string
	Name string
}

type ModuleCall struct {
	Name   string
	Source string
}

func CollectVariables(modulePath string) []Variable {
	var variables []Variable
	
	files, _ := filepath.Glob(filepath.Join(modulePath, "*.tf"))
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			continue
		}

		varRegex := regexp.MustCompile(`variable\s+"([^"]+)"\s*\{([^}]*)\}`)
		matches := varRegex.FindAllSubmatch(content, -1)

		for _, match := range matches {
			v := Variable{
				Name:     string(match[1]),
				Required: true,
			}

			block := string(match[2])

			if descMatch := regexp.MustCompile(`description\s*=\s*"([^"]+)"`).FindSubmatch([]byte(block)); descMatch != nil {
				v.Description = string(descMatch[1])
			}

			if typeMatch := regexp.MustCompile(`type\s*=\s*([^\n]+)`).FindSubmatch([]byte(block)); typeMatch != nil {
				v.Type = strings.TrimSpace(string(typeMatch[1]))
			}

			if defaultMatch := regexp.MustCompile(`default\s*=\s*([^\n]+)`).FindSubmatch([]byte(block)); defaultMatch != nil {
				v.Default = strings.TrimSpace(string(defaultMatch[1]))
				v.Required = false
			}

			variables = append(variables, v)
		}
	}

	return variables
}

func CollectOutputs(modulePath string) []Output {
	var outputs []Output

	files, _ := filepath.Glob(filepath.Join(modulePath, "*.tf"))
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			continue
		}

		outRegex := regexp.MustCompile(`output\s+"([^"]+)"\s*\{([^}]*)\}`)
		matches := outRegex.FindAllSubmatch(content, -1)

		for _, match := range matches {
			o := Output{
				Name: string(match[1]),
			}

			block := string(match[2])

			if descMatch := regexp.MustCompile(`description\s*=\s*"([^"]+)"`).FindSubmatch([]byte(block)); descMatch != nil {
				o.Description = string(descMatch[1])
			}

			if valueMatch := regexp.MustCompile(`value\s*=\s*([^\n]+)`).FindSubmatch([]byte(block)); valueMatch != nil {
				o.Value = strings.TrimSpace(string(valueMatch[1]))
			}

			outputs = append(outputs, o)
		}
	}

	return outputs
}

func CollectResources(modulePath string) []Resource {
	var resources []Resource

	files, _ := filepath.Glob(filepath.Join(modulePath, "*.tf"))
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			continue
		}

		resRegex := regexp.MustCompile(`resource\s+"([^"]+)"\s+"([^"]+)"`)
		matches := resRegex.FindAllSubmatch(content, -1)

		for _, match := range matches {
			r := Resource{
				Type: string(match[1]),
				Name: string(match[2]),
			}
			resources = append(resources, r)
		}
	}

	return resources
}

func CollectModuleCalls(modulePath string) []ModuleCall {
	var modules []ModuleCall

	files, _ := filepath.Glob(filepath.Join(modulePath, "*.tf"))
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			continue
		}

		modRegex := regexp.MustCompile(`module\s+"([^"]+)"\s*\{([^}]*)\}`)
		matches := modRegex.FindAllSubmatch(content, -1)

		for _, match := range matches {
			m := ModuleCall{
				Name: string(match[1]),
			}

			block := string(match[2])

			if sourceMatch := regexp.MustCompile(`source\s*=\s*"([^"]+)"`).FindSubmatch([]byte(block)); sourceMatch != nil {
				m.Source = string(sourceMatch[1])
			}

			modules = append(modules, m)
		}
	}

	return modules
}

func FindReadme(modulePath string) string {
	possibleNames := []string{"README.md", "readme.md", "README.MD", "README", "readme"}
	for _, name := range possibleNames {
		path := filepath.Join(modulePath, name)
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return ""
}

func IsModuleDir(path string) bool {
	files, err := filepath.Glob(filepath.Join(path, "*.tf"))
	if err != nil {
		return false
	}
	return len(files) > 0
}
