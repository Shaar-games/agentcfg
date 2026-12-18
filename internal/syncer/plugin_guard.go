package syncer

// Load faults mean a plugin or component failed to load. Absence from the
// resolved config is not an intentional deletion, so managed skills, MCP
// entries, and instructions stay on disk and in the ownership manifest.
// Deleting the plugin directory entirely does not record a load fault, and a
// later sync may still prune those copies.

func (p *Plan) noteLoadFaults(faults []string) {
	p.loadFaults = append([]string{}, faults...)
	for _, fault := range p.loadFaults {
		p.Warnings = append(p.Warnings, "not removing managed skills, MCP entries, or instructions after a load failure: "+fault)
	}
}

func (p *Plan) blockManagedRemoval() bool {
	return len(p.loadFaults) != 0
}

// keepOwnedMCP reports whether an owned MCP name that is absent from the
// editable desired set must remain in the native file and the ownership map.
func (p *Plan) keepOwnedMCP(name string) bool {
	if p.blockManagedRemoval() {
		return true
	}
	return p.selection.preservesServer(name)
}

// keepManagedSkill reports whether an owned skill must not be removed.
// A zero record is not ownership; adoption of a new destination still proceeds.
func (p *Plan) keepManagedSkill(source, destination string, previous skillRecord) bool {
	if previous.Source == "" && previous.SourceHash == "" && previous.Fingerprint == "" && previous.Mode == "" {
		return false
	}
	if p.blockManagedRemoval() {
		return true
	}
	return p.selection.preservesSkill(source, destination)
}
