package systembackuptrial

// Only compare data destined for the shared workspace mount. The Lite
// sidecar includes tar headers and encryption overhead. Existing files on a
// resumed target and filesystem allocation may change actual space needed.
type workspaceEstimate struct {
	Reference   uint64  `json:"reference_bytes"`
	LiteArchive bool    `json:"lite_archive"`
	Available   *uint64 `json:"available_bytes,omitempty"`
}

func sharedWorkspaceEstimate(m manifest) *workspaceEstimate {
	var estimate workspaceEstimate
	included := false
	add := func(size int64) {
		included = true
		if size > 0 {
			estimate.Reference += uint64(size)
		}
	}
	if m.Lite != nil {
		add(m.Lite.Size)
		estimate.LiteArchive = true
	}
	if m.Workspace != nil && m.proWorkspace() == nil {
		add(m.Workspace.Bytes)
	}
	for _, item := range m.Contents {
		if !item.Pro && item.Workspace != nil {
			add(item.Workspace.Bytes)
		}
	}
	if m.Team != nil {
		add(m.Team.Bytes)
	}
	for _, team := range m.Teams {
		add(team.Bytes)
	}
	if !included {
		return nil
	}
	return &estimate
}

func (s *Service) workspaceEstimate(m manifest) *workspaceEstimate {
	estimate := sharedWorkspaceEstimate(m)
	if estimate == nil {
		return nil
	}
	root, err := s.openWorkspaceTarget()
	if err != nil {
		return estimate
	}
	defer root.Close()
	if volume, err := archiveCapacity(root); err == nil && volume != nil {
		estimate.Available = &volume.Available
	}
	return estimate
}
