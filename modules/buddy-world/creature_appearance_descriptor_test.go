package buddyworld

import (
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/types/descriptorpb"
	"os"
	"path/filepath"
	"testing"
)

func TestCreatureAppearanceDescriptorClosuresMatchBinary(t *testing.T) {
	expected := protodesc.ToFileDescriptorProto(worldv1.File_modules_buddy_world_world_proto)
	paths, err := filepath.Glob("../*/module.pb")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var set descriptorpb.FileDescriptorSet
		if err := proto.Unmarshal(data, &set); err != nil {
			t.Fatal(err)
		}
		for _, file := range set.File {
			if file.GetName() == expected.GetName() {
				count++
				if !proto.Equal(file, expected) {
					t.Fatalf("descriptor closure differs: %s", path)
				}
			}
		}
	}
	if count != 9 {
		t.Fatalf("expected nine World import closures, got %d", count)
	}
}
