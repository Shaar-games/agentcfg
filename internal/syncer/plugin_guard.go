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

func (p *Plan) keepManagedSkill(previous skillRecord) bool {
	// Legacy manifests lack the source ID. A folder name alone cannot authorize selective removal.
	return p.blockManagedRemoval() || !p.selection.allowsSkill(previous.Name)
}
