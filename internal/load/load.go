// Package load reads manifests into a Lift snapshot plus Plimsoll's own
// Agent and McpServer objects.
package load

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/leeclarkuk/Lift/pkg/ingest"
	"github.com/leeclarkuk/Lift/pkg/model"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/leeclarkuk/Plimsoll/api/v1alpha1"
)

// Input is everything read from the manifests.
type Input struct {
	Snapshot   *model.Snapshot
	Agents     []v1alpha1.Agent
	McpServers map[string]v1alpha1.McpServer // keyed by namespace/name
	Warnings   []string
}

// Files reads manifests from files and directories. Namespaced objects
// without a namespace go in defaultNamespace.
func Files(paths []string, defaultNamespace string) (*Input, error) {
	if len(paths) == 0 {
		return nil, errors.New("no input paths given")
	}
	if defaultNamespace == "" {
		defaultNamespace = "default"
	}
	b := ingest.NewBuilder(ingest.Options{DefaultNamespace: defaultNamespace, Cluster: strings.Join(paths, ",")})
	if err := b.AddPaths(paths); err != nil {
		return nil, err
	}
	b.AddDefaultRoles()

	in := &Input{McpServers: map[string]v1alpha1.McpServer{}}
	files, err := expand(paths)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if err := in.addFile(f, defaultNamespace); err != nil {
			return nil, err
		}
	}
	in.Snapshot = b.Snapshot()
	in.Warnings = append(in.Warnings, in.Snapshot.Warnings...)
	sort.Slice(in.Agents, func(i, j int) bool { return Key(in.Agents[i].Metadata) < Key(in.Agents[j].Metadata) })
	return in, nil
}

// Key is namespace/name.
func Key(m v1alpha1.ObjectMeta) string { return m.Namespace + "/" + m.Name }

func expand(paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		if p == "-" {
			return nil, errors.New("stdin is not supported yet")
		}
		st, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			out = append(out, p)
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			switch strings.ToLower(filepath.Ext(path)) {
			case ".yaml", ".yml", ".json":
				if !d.IsDir() {
					out = append(out, path)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (in *Input) addFile(path, defaultNamespace string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	for i := 0; ; i++ {
		var obj map[string]any
		if err := dec.Decode(&obj); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("%s: document %d: %w", path, i+1, err)
		}
		if err := in.addObject(obj, path, defaultNamespace); err != nil {
			return err
		}
	}
}

func (in *Input) addObject(obj map[string]any, origin, defaultNamespace string) error {
	if obj == nil || obj["apiVersion"] != v1alpha1.APIVersion {
		return nil
	}
	raw, err := yaml.Marshal(obj)
	if err != nil {
		return err
	}
	switch obj["kind"] {
	case v1alpha1.KindAgent:
		var a v1alpha1.Agent
		if err := yaml.UnmarshalStrict(raw, &a); err != nil {
			return fmt.Errorf("%s: Agent: %w", origin, err)
		}
		if a.Metadata.Namespace == "" {
			a.Metadata.Namespace = defaultNamespace
		}
		in.Agents = append(in.Agents, a)
	case v1alpha1.KindMcpServer:
		var s v1alpha1.McpServer
		if err := yaml.UnmarshalStrict(raw, &s); err != nil {
			return fmt.Errorf("%s: McpServer: %w", origin, err)
		}
		if s.Metadata.Namespace == "" {
			s.Metadata.Namespace = defaultNamespace
		}
		k := Key(s.Metadata)
		if _, dup := in.McpServers[k]; dup {
			in.Warnings = append(in.Warnings, fmt.Sprintf("%s: McpServer %s defined more than once; the last one wins", origin, k))
		}
		in.McpServers[k] = s
	default:
		in.Warnings = append(in.Warnings, fmt.Sprintf("%s: unknown kind %v in %s", origin, obj["kind"], v1alpha1.APIVersion))
	}
	return nil
}
