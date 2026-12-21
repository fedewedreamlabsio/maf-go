package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
)

type fsReadInput struct {
	Path string `json:"path"`
}

type fsWriteInput struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
}

type fsListInput struct {
	Path string `json:"path"`
}

func NewFSReadTool() Tool {
	return NewTypedTool("fs.read", invokeFSRead, validateFSPath)
}

func NewFSWriteTool() Tool {
	return NewTypedTool("fs.write", invokeFSWrite, validateFSWrite)
}

func NewFSListTool() Tool {
	return NewTypedTool("fs.list", invokeFSList, validateFSPath)
}

func validateFSPath[T interface{ GetPath() string }](input T) error {
	if strings.TrimSpace(input.GetPath()) == "" {
		return fmt.Errorf("path is required")
	}

	return nil
}

func validateFSWrite(input fsWriteInput) error {
	if err := validateFSPath(input); err != nil {
		return err
	}

	if input.Content == nil {
		return fmt.Errorf("content is required")
	}

	return nil
}

func (i fsReadInput) GetPath() string  { return i.Path }
func (i fsWriteInput) GetPath() string { return i.Path }
func (i fsListInput) GetPath() string  { return i.Path }

func invokeFSRead(_ context.Context, input fsReadInput) (map[string]any, error) {
	data, err := os.ReadFile(input.Path)
	if err != nil {
		return nil, wrapFilesystemError("read", input.Path, err)
	}

	return map[string]any{
		"path":    input.Path,
		"content": string(data),
	}, nil
}

func invokeFSWrite(_ context.Context, input fsWriteInput) (map[string]any, error) {
	content := ""
	if input.Content != nil {
		content = *input.Content
	}

	if err := os.WriteFile(input.Path, []byte(content), 0o644); err != nil {
		return nil, wrapFilesystemError("write", input.Path, err)
	}

	return map[string]any{
		"path":          input.Path,
		"bytes_written": len([]byte(content)),
	}, nil
}

func invokeFSList(_ context.Context, input fsListInput) (map[string]any, error) {
	entries, err := os.ReadDir(input.Path)
	if err != nil {
		return nil, wrapFilesystemError("list", input.Path, err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)

	return map[string]any{
		"path":    input.Path,
		"entries": names,
	}, nil
}

func wrapFilesystemError(action, path string, err error) error {
	if err == nil {
		return nil
	}

	if errors.Is(err, os.ErrNotExist) {
		return NewClassifiedError("not_found", fmt.Errorf("cannot %s %q: path does not exist", action, path))
	}

	if errors.Is(err, os.ErrPermission) {
		return NewClassifiedError("permission_denied", fmt.Errorf("cannot %s %q: permission denied", action, path))
	}

	return fmt.Errorf("cannot %s %q: %w", action, path, err)
}
