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
	"github.com/leeclarkuk/Plimsoll/internal/cloud"
)

// Input is everything read from the manifests.
type Input struct {
	Snapshot   *model.Snapshot
	Agents     []v1alpha1.Agent
	McpServers map[string]v1alpha1.McpServer // keyed by namespace/name
	// AWS holds the IAM objects Crossplane manages.
	AWS *cloud.Index
	// RoleARNs maps namespace/name of a ServiceAccount to its IRSA annotation.
	RoleARNs map[string]string
	Warnings []string

	strict bool // reject unknown fields, for manifests a person wrote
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

	in := newInput(true)
	files, err := expand(paths)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if err := in.addFile(f, defaultNamespace); err != nil {
			return nil, err
		}
	}
	in.finish(b)
	return in, nil
}

func newInput(strict bool) *Input {
	return &Input{McpServers: map[string]v1alpha1.McpServer{}, AWS: cloud.NewIndex(), RoleARNs: map[string]string{}, strict: strict}
}

func (in *Input) finish(b *ingest.Builder) {
	in.AWS.Resolve()
	in.Snapshot = b.Snapshot()
	in.Warnings = append(in.Warnings, in.Snapshot.Warnings...)
	in.Warnings = append(in.Warnings, in.AWS.Warnings...)
	sort.Slice(in.Agents, func(i, j int) bool { return Key(in.Agents[i].Metadata) < Key(in.Agents[j].Metadata) })
}

// DecodeAgent reads an Agent from JSON or YAML, ignoring fields Plimsoll
// does not model (live objects carry uid, managedFields and so on).
func DecodeAgent(raw []byte) (v1alpha1.Agent, error) {
	var a v1alpha1.Agent
	err := yaml.Unmarshal(raw, &a)
	return a, err
}

// WithAgents returns a copy of in whose Agents are replaced by agents.
func (in *Input) WithAgents(agents ...v1alpha1.Agent) *Input {
	out := *in
	out.Agents = agents
	return &out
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
	if obj == nil {
		return nil
	}
	if items, ok := obj["items"].([]any); ok && strings.HasSuffix(fmt.Sprint(obj["kind"]), "List") {
		for _, it := range items {
			if m, ok := it.(map[string]any); ok {
				if err := in.addObject(m, origin, defaultNamespace); err != nil {
					return err
				}
			}
		}
		return nil
	}
	apiVersion, _ := obj["apiVersion"].(string)
	if cloud.IsAWS(apiVersion) {
		in.AWS.Add(obj, origin)
		return nil
	}
	if apiVersion == "v1" && obj["kind"] == "ServiceAccount" {
		md, _ := obj["metadata"].(map[string]any)
		ann, _ := md["annotations"].(map[string]any)
		if arn, _ := ann[cloud.IRSAAnnotation].(string); arn != "" {
			ns, _ := md["namespace"].(string)
			if ns == "" {
				ns = defaultNamespace
			}
			name, _ := md["name"].(string)
			in.RoleARNs[ns+"/"+name] = arn
		}
		return nil
	}
	if apiVersion != v1alpha1.APIVersion {
		return nil
	}
	raw, err := yaml.Marshal(obj)
	if err != nil {
		return err
	}
	unmarshal := func(b []byte, v any) error { return yaml.Unmarshal(b, v) }
	if in.strict {
		unmarshal = func(b []byte, v any) error { return yaml.UnmarshalStrict(b, v) }
	}
	switch obj["kind"] {
	case v1alpha1.KindAgent:
		var a v1alpha1.Agent
		if err := unmarshal(raw, &a); err != nil {
			return fmt.Errorf("%s: Agent: %w", origin, err)
		}
		if a.Metadata.Namespace == "" {
			a.Metadata.Namespace = defaultNamespace
		}
		in.Agents = append(in.Agents, a)
	case v1alpha1.KindMcpServer:
		var s v1alpha1.McpServer
		if err := unmarshal(raw, &s); err != nil {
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
