package moddisc

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// manifestMethodPath matches a /package.Service/Method gRPC method path: the
// leading slash, a dotted protobuf package with its service name, and the
// method name. Any manifest string of this shape is treated as a named method
// path, whichever section names it.
var manifestMethodPath = regexp.MustCompile(`^/[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*/[A-Za-z_][A-Za-z0-9_]*$`)

// manifestPathRef is one gRPC method path a manifest names, together with the
// manifest key path that names it (for example "rpc.cast_spell",
// "packets.SMSG_GOSSIP_MESSAGE" or "lifecycle.before_logout").
type manifestPathRef struct {
	key  string
	path string
}

// collectManifestPaths walks a decoded manifest tree and records every string
// that looks like a /package.Service/Method path. Map keys are checked as well
// as values, so a section may name method paths on either side of a mapping.
func collectManifestPaths(node any, prefix string, refs *[]manifestPathRef) {
	switch value := node.(type) {
	case map[string]any:
		for key, child := range value {
			keyPath := key
			if prefix != "" {
				keyPath = prefix + "." + key
			}
			if manifestMethodPath.MatchString(key) {
				*refs = append(*refs, manifestPathRef{key: keyPath, path: key})
			}
			collectManifestPaths(child, keyPath, refs)
		}
	case map[any]any:
		for key, child := range value {
			keyText := fmt.Sprint(key)
			keyPath := keyText
			if prefix != "" {
				keyPath = prefix + "." + keyText
			}
			if manifestMethodPath.MatchString(keyText) {
				*refs = append(*refs, manifestPathRef{key: keyPath, path: keyText})
			}
			collectManifestPaths(child, keyPath, refs)
		}
	case []any:
		for i, child := range value {
			collectManifestPaths(child, prefix+"["+strconv.Itoa(i)+"]", refs)
		}
	case string:
		if manifestMethodPath.MatchString(value) {
			*refs = append(*refs, manifestPathRef{key: prefix, path: value})
		}
	}
}

// TestManifestMethodPathsExistInModuleDescriptors verifies that every gRPC
// method path a modules/*/module.yaml names — under rpc, packets, lifecycle or
// any other section — resolves to a service method inside that module's own
// descriptor set. The manifest is the contract callers use to reach a module;
// a path that exists only in the manifest is invisible to the compiled Go
// APIs and fails at the first call that names it.
func TestManifestMethodPathsExistInModuleDescriptors(t *testing.T) {
	manifests, err := filepath.Glob(filepath.Join("..", "..", "..", "modules", "*", "module.yaml"))
	if err != nil {
		t.Fatalf("scan module manifests: %v", err)
	}
	if len(manifests) == 0 {
		t.Fatal("no module manifests found under modules/")
	}
	verified := 0
	for _, manifestPath := range manifests {
		module := filepath.Base(filepath.Dir(manifestPath))
		body, err := os.ReadFile(manifestPath)
		if err != nil {
			t.Errorf("%s: %v", module, err)
			continue
		}
		var tree any
		if err := yaml.Unmarshal(body, &tree); err != nil {
			t.Errorf("%s: %v", module, err)
			continue
		}
		var refs []manifestPathRef
		collectManifestPaths(tree, "", &refs)
		if len(refs) == 0 {
			t.Errorf("%s: manifest names no gRPC method paths", module)
			continue
		}
		// Check the descriptor set the manifest itself names; every
		// maintained module ships module.pb.
		var header struct {
			GRPC struct {
				DescriptorSet string `yaml:"descriptor_set"`
			} `yaml:"grpc"`
		}
		descriptor := "module.pb"
		if err := yaml.Unmarshal(body, &header); err == nil && header.GRPC.DescriptorSet != "" {
			descriptor = header.GRPC.DescriptorSet
		}
		raw, err := os.ReadFile(filepath.Join(filepath.Dir(manifestPath), descriptor))
		if err != nil {
			t.Errorf("%s: %s: %v", module, descriptor, err)
			continue
		}
		set := &descriptorpb.FileDescriptorSet{}
		if err := proto.Unmarshal(raw, set); err != nil {
			t.Errorf("%s: %s: %v", module, descriptor, err)
			continue
		}
		files, err := protodesc.NewFiles(set)
		if err != nil {
			t.Errorf("%s: %s: %v", module, descriptor, err)
			continue
		}
		for _, ref := range refs {
			parts := strings.Split(strings.TrimPrefix(ref.path, "/"), "/")
			serviceName := protoreflect.FullName(parts[0])
			found, err := files.FindDescriptorByName(serviceName)
			if err != nil {
				t.Errorf("%s: manifest key %q: %s names service %s, which %s does not contain: %v", module, ref.key, ref.path, parts[0], descriptor, err)
				continue
			}
			service, ok := found.(protoreflect.ServiceDescriptor)
			if !ok {
				t.Errorf("%s: manifest key %q: %s names %s, which is not a service in %s", module, ref.key, ref.path, parts[0], descriptor)
				continue
			}
			if service.Methods().ByName(protoreflect.Name(parts[1])) == nil {
				t.Errorf("%s: manifest key %q: %s has no method %s in %s", module, ref.key, ref.path, parts[1], descriptor)
				continue
			}
			verified++
		}
		t.Logf("%s: verified %d manifest method paths against %s", module, len(refs), descriptor)
	}
	if verified == 0 {
		t.Fatal("no manifest method paths were verified")
	}
	t.Logf("verified %d manifest method paths across %d modules", verified, len(manifests))
}
