package webui

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestManagerOmittedEndpointKeepsItsNameReserved(t *testing.T) {
	for _, initiallyEnabled := range []bool{true, false} {
		name := "disabled identity"
		if initiallyEnabled {
			name = "running identity"
		}
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			backend := newFakeBackend()
			manager := managerForTest(t, directory, backend)
			initial := settingsForTest(2)
			initial.Endpoints[0].Enabled = initiallyEnabled
			applySettings(t, manager, initial)
			before := manager.Config()
			persisted := readSaved(t, directory)
			reserved, unchanged := before.Endpoints[0], before.Endpoints[1]
			unchangedProcess := backend.started(unchanged.UUID)[0]
			reservedProcesses := backend.started(reserved.UUID)
			candidate := Settings{
				Interface: before.Interface, LANAddress: before.LANAddress,
				Endpoints: []Endpoint{unchanged, {
					UUID: "RINCON_SYNTHETIC_NEW", Name: reserved.Name, Enabled: true,
				}},
			}
			for _, collision := range []string{reserved.Name, strings.ToUpper(reserved.Name)} {
				candidate.Endpoints[1].Name = collision
				if err := manager.Apply(candidate); err == nil {
					t.Fatalf("omitted identity's name %q was reused", collision)
				}
				if !reflect.DeepEqual(manager.Config(), before) || !bytes.Equal(readSaved(t, directory), persisted) {
					t.Fatal("rejected name collision changed live or persisted configuration")
				}
				if unchangedProcess.stopCount() != 0 || len(backend.started(unchanged.UUID)) != 1 || len(backend.started(candidate.Endpoints[1].UUID)) != 0 {
					t.Fatal("rejected name collision disrupted playback or started a replacement")
				}
				for _, process := range reservedProcesses {
					if process.stopCount() != 0 {
						t.Fatal("rejected omission stopped the original endpoint")
					}
				}
			}
			// A corrected save succeeds without consuming the reserved identity's slot.
			candidate.Endpoints[1].Name = "A different destination"
			applySettings(t, manager, candidate)
			after := manager.Config()
			if len(after.Endpoints) != 3 || after.Endpoints[1].Slot != 2 {
				t.Fatalf("corrected save lost identity or slot allocation: %+v", after.Endpoints)
			}
			retained := after.Endpoints[2]
			if retained.UUID != reserved.UUID || retained.Name != reserved.Name || retained.Slot != reserved.Slot || retained.Enabled {
				t.Fatalf("omitted endpoint was not retained disabled: %+v", retained)
			}
			if unchangedProcess.stopCount() != 0 || len(backend.started(unchanged.UUID)) != 1 {
				t.Fatal("corrected save disturbed the unchanged destination")
			}
		})
	}
}
