package state

import (
	"fmt"
	"slices"

	"github.com/skelz0r/ags/internal/config"
)

func (s *State) RefuseLocal(path, sum string) {
	if !slices.Contains(s.RefusedLocal[path], sum) {
		s.RefusedLocal[path] = append(s.RefusedLocal[path], sum)
	}
}

func (s *State) AcceptLocal(p *config.Project) {
	left := slices.DeleteFunc(s.RefusedLocal[p.LocalFile], func(sum string) bool { return sum == p.LocalSum })
	if s.RefusedLocal[p.LocalFile] = left; len(left) == 0 {
		delete(s.RefusedLocal, p.LocalFile)
	}
}

func (s *State) CheckLocal(p *config.Project) config.Issues {
	if !slices.Contains(s.RefusedLocal[p.LocalFile], p.LocalSum) {
		return nil
	}
	return config.Issues{{File: p.LocalFile, Message: fmt.Sprintf("git tracked this same content before, so you may not have written it: ags approve %s shows it and puts it in service, or ags add when the project is not registered", p.Name)}}
}
