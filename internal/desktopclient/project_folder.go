package desktopclient

import (
	"context"
	"net/http"
	"time"

	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

// Only the launcher's private channel can turn a native folder choice into
// a browser reference. Never send the path, file identity or token back.
type projectFolder struct {
	ref, path, identity, generation, request string
	revision                                 uint64
	expires                                  time.Time
}

func (s *Endpoint) projectFolder(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token        string `json:"token"`
		ConnectionID string `json:"connection_id"`
		Revision     uint64 `json:"revision"`
		Workspace    string `json:"workspace"`
	}
	if r.Method != http.MethodPost || !s.DesktopEntry || s.Remote.Desktop == nil || s.Remote.Desktop.Projects == nil || !s.HasTrustedView(r) {
		http.Error(w, errProjectAccess.Error(), 403)
		return
	}
	if !ReadJSON(w, r, &in) {
		return
	}
	if !EqualSecret(s.Token, in.Token) {
		http.Error(w, errProjectAccess.Error(), 403)
		return
	}
	d := s.Remote.Desktop
	d.change.Lock()
	defer d.change.Unlock()
	if d.checkGeneration(in.ConnectionID) != nil || d.Active != nil && d.Active.Mode == "remote" {
		http.Error(w, ErrViewChanged.Error(), 409)
		return
	}
	c, err := d.Projects.List()
	if err != nil || c.Revision != in.Revision {
		http.Error(w, errProjectChanged.Error(), 409)
		return
	}
	identity, err := sp.DirectoryID(in.Workspace)
	if err != nil {
		http.Error(w, sp.ErrProjectBoundary.Error(), 409)
		return
	}
	d.folder = projectFolder{ref: RandomToken(), path: in.Workspace, identity: identity, generation: in.ConnectionID, revision: in.Revision, expires: time.Now().Add(2 * time.Minute)}
	JSONReply(w, map[string]string{"folder_ref": d.folder.ref})
}

type projectCreator interface {
	CreateProject(context.Context, string, string, string, uint64) (sp.Project, error)
}

func (d *DesktopGateway) createProject(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ConnectionID string `json:"connection_id"`
		Revision     uint64 `json:"revision"`
		Name         string `json:"name"`
		Ref          string `json:"folder_ref"`
		Request      string `json:"request_id"`
	}
	if !ReadJSON(w, r, &in) {
		return
	}
	d.change.Lock()
	defer d.change.Unlock()
	creator, ok := d.Projects.(projectCreator)
	f := &d.folder
	if !ok || d.checkGeneration(in.ConnectionID) != nil || f.generation != in.ConnectionID || f.revision != in.Revision ||
		!sp.ValidID(in.Request) || !EqualSecret(in.Ref, f.ref) || !time.Now().Before(f.expires) || f.request != "" && f.request != in.Request {
		http.Error(w, errProjectChanged.Error(), 409)
		return
	}
	identity, err := sp.DirectoryID(f.path)
	if err != nil || identity != f.identity {
		http.Error(w, sp.ErrProjectBoundary.Error(), 409)
		return
	}
	f.request = in.Request
	item, err := creator.CreateProject(r.Context(), in.Name, f.path, in.Request, in.Revision)
	if err != nil {
		http.Error(w, "项目名称、目录授权或登记版本冲突，请检查后重试", 409)
		return
	}
	JSONReply(w, map[string]string{"id": item.ID, "name": item.Name})
}
