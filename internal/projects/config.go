package projects

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"go.yaml.in/yaml/v3"
)

func config(path string) ([]byte, error) {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("unexpected AgentKit config path")
	}
	return os.ReadFile(path)
}

func prefs(data []byte) (map[string]any, error) {
	var values map[string]any
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&values); err != nil && err != io.EOF {
		return nil, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("expected a single AgentKit YAML document")
	}
	if values == nil {
		values = map[string]any{}
	}
	return values, nil
}

func disabled(settings map[string]any, explicit bool) bool {
	section, ok := settings["telemetry"].(map[string]any)
	if !ok {
		return !explicit && settings["telemetry"] == nil
	}
	value, present := section["enabled"]
	return value == false || (!explicit && !present)
}

func preserved(before, after any) bool {
	old, ok := before.(map[string]any)
	if !ok {
		return reflect.DeepEqual(before, after)
	}
	current, ok := after.(map[string]any)
	if !ok {
		return false
	}
	for key, v := range old {
		if next, found := current[key]; !found || !preserved(v, next) {
			return false
		}
	}
	return true
}

func temporary(parent, pattern string, data []byte) (string, error) {
	f, err := os.CreateTemp(parent, pattern)
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func restoreConfig(path string, original []byte, settings map[string]any) error {
	if linked(filepath.Dir(path)) {
		return errors.New("unexpected AgentKit config path")
	}
	current, err := config(path)
	if err != nil || reflect.DeepEqual(current, original) {
		return err
	}
	parent := filepath.Dir(path)
	if current != nil {
		if values, err := prefs(current); err == nil && preserved(settings, values) {
			return nil
		}
		conflict, err := temporary(parent, "config-conflict-*", current)
		if err != nil {
			return err
		}
		fmt.Println("  Unexpected updated configuration saved to", conflict)
	}
	tmp, err := temporary(parent, "", original)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	now, err := config(path)
	if err != nil || !reflect.DeepEqual(now, current) {
		return errors.New("config changed again, manual review needed")
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	return errors.New("unexpected change to project settings, original restored")
}

// Edit the syntax tree to retain comments, key ordering and quoted scalars.
// Compare a separately decoded map to guard against alias side effects.
func mappingValue(node *yaml.Node, key string, kind yaml.Kind) (*yaml.Node, error) {
	if node.Kind != yaml.MappingNode {
		return nil, errors.New("expected AgentKit settings mapping")
	}
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			child := node.Content[i+1]
			if child.Kind != kind {
				return nil, fmt.Errorf("invalid or linked AgentKit setting %s", key)
			}
			return child, nil
		}
	}
	child := &yaml.Node{Kind: kind}
	node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, child)
	return child, nil
}

func editConfig(before []byte, edits map[string]string) ([]byte, error) {
	expected, err := prefs(before)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err = yaml.Unmarshal(before, &doc); err != nil {
		return nil, err
	}
	empty := len(doc.Content) == 0
	if empty {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	}
	root := doc.Content[0]
	if root.Tag == "!!null" {
		root.Kind = yaml.MappingNode
		root.Tag = "!!map"
		root.Value = ""
	}
	for _, name := range slices.Sorted(maps.Keys(edits)) {
		node, values := root, expected
		for _, key := range []string{"agent_models", "codex", "agents", name} {
			node, err = mappingValue(node, key, yaml.MappingNode)
			if err != nil {
				return nil, err
			}
			if _, ok := values[key]; !ok {
				values[key] = map[string]any{}
			}
			var ok bool
			values, ok = values[key].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("invalid AgentKit setting %s", key)
			}
		}
		model, err := mappingValue(node, "model", yaml.ScalarNode)
		if err != nil {
			return nil, err
		}
		model.Tag = "!!str"
		model.Value = edits[name]
		values["model"] = edits[name]
	}
	var buf bytes.Buffer
	if empty && len(bytes.TrimSpace(before)) != 0 {
		buf.Write(bytes.TrimRight(before, " \r\n\t"))
		buf.WriteString("\n\n")
	}
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err = encoder.Encode(&doc); err != nil {
		return nil, err
	}
	if err = encoder.Close(); err != nil {
		return nil, err
	}
	actual, err := prefs(buf.Bytes())
	if err != nil || !reflect.DeepEqual(actual, expected) {
		return nil, errors.New("updating models would alter unrelated AgentKit settings")
	}
	return buf.Bytes(), nil
}

func (p project) prepare(path string, before, after []byte) (string, error) {
	tmp, err := temporary(filepath.Dir(path), "*.yaml", after)
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			os.Remove(tmp)
		}
	}()
	data, err := p.query("config", "prefs", "validate", "--file", tmp)
	if err == nil && !data.valid() {
		err = errors.New("AgentKit rejected the proposed project config")
	}
	if err != nil {
		return "", err
	}
	current, err := regularData(path)
	if err == nil && !reflect.DeepEqual(before, current) {
		err = errors.New("project config changed during update")
	}
	if err == nil && current != nil {
		var st os.FileInfo
		st, err = os.Stat(path)
		if err == nil {
			err = os.Chmod(tmp, st.Mode().Perm())
		}
	}
	return tmp, err
}
