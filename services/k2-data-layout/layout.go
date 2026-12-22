package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
)

type manifest struct {
	Directories []struct {
		Path        string `json:"path"`
		Mode        string `json:"mode"`
		Application string `json:"application,omitempty"`
		UID         *int   `json:"uid,omitempty"`
		GID         *int   `json:"gid,omitempty"`
		User        string `json:"user,omitempty"`
		Group       string `json:"group,omitempty"`
	} `json:"directories"`
	Shared            []string               `json:"shared_directories"`
	SharedPermissions []sharedPermissionSpec `json:"shared_directory_permissions,omitempty"`
	Links             []link                 `json:"links"`
}

type sharedPermissionSpec struct {
	Path  string `json:"path"`
	Mode  string `json:"mode"`
	User  string `json:"user"`
	Group string `json:"group"`
}

type sharedPermission struct {
	mode     fs.FileMode
	uid, gid int
}

type link struct {
	Path   string `json:"path"`
	Target string `json:"target"`
}

type managedDirectory struct {
	directory
	uid, gid *int
}

type layout struct {
	dirs              []managedDirectory
	shared            []string
	sharedPermissions map[string]sharedPermission
	links             []link
}

func loadLayout(path string, applications []string) (layout, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return layout{}, err
	}
	defer root.Close()
	data, err := bootfile.Read(root, filepath.Base(path), 64<<10, false)
	if err != nil {
		return layout{}, err
	}
	return parseLayout(data, applications)
}

func validPath(path string) bool {
	return path != "." && fs.ValidPath(path) && !strings.ContainsAny(path, "\\\x00")
}

func managedPath(path string) bool {
	return validPath(path) && (path == managedRoot || strings.HasPrefix(path, managedRoot+"/"))
}

var applicationTag = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

func ownerID(id *int, name string, lookup func(string) (string, error)) (*int, error) {
	if name == "" {
		return id, nil
	}
	if id != nil {
		return nil, errors.New("declare ownership by ID or name")
	}
	value, err := lookup(name)
	if err != nil {
		return nil, err
	}
	resolved, err := strconv.Atoi(value)
	if err != nil || resolved < 0 {
		return nil, fmt.Errorf("invalid ID for %q", name)
	}
	return &resolved, nil
}

func lookupUser(name string) (string, error) {
	account, err := user.Lookup(name)
	if err != nil {
		return "", err
	}
	return account.Uid, nil
}

func lookupGroup(name string) (string, error) {
	group, err := user.LookupGroup(name)
	if err != nil {
		return "", err
	}
	return group.Gid, nil
}

func directoryMode(value string) (fs.FileMode, error) {
	bits, err := strconv.ParseUint(value, 8, 12)
	if err != nil || len(value) != 4 || bits & ^uint64(03777) != 0 {
		return 0, fmt.Errorf("invalid directory mode %q", value)
	}
	mode := fs.FileMode(bits & 0777)
	if bits&02000 != 0 {
		mode |= fs.ModeSetgid
	}
	if bits&01000 != 0 {
		mode |= fs.ModeSticky
	}
	return mode, nil
}

func parseLayout(data []byte, applications []string) (layout, error) {
	var source manifest
	if err := control.Decode(data, &source); err != nil {
		return layout{}, err
	}
	if len(source.Directories) == 0 || len(source.Directories)+len(source.Shared)+len(source.SharedPermissions)+len(source.Links) > 256 {
		return layout{}, errors.New("layout must contain at least one managed directory and at most 256 entries")
	}
	plan := layout{}
	tags := make(map[string]bool)
	used := make(map[string]bool)
	managed := make(map[string]bool)
	shared := make(map[string]bool)
	for _, dir := range source.Directories {
		if !managedPath(dir.Path) || used[dir.Path] {
			return layout{}, fmt.Errorf("invalid or duplicate managed directory %q", dir.Path)
		}
		if dir.Application != "" && !applicationTag.MatchString(dir.Application) {
			return layout{}, fmt.Errorf("unknown application tag %q", dir.Application)
		}
		mode, err := directoryMode(dir.Mode)
		if err != nil {
			return layout{}, fmt.Errorf("%s: %w", dir.Path, err)
		}
		for _, id := range []*int{dir.UID, dir.GID} {
			if id != nil && *id < 0 {
				return layout{}, fmt.Errorf("invalid ownership for %q", dir.Path)
			}
		}
		used[dir.Path] = true
		if dir.Application != "" {
			tags[dir.Application] = true
		}
		if dir.Application != "" && applications != nil && !slices.Contains(applications, dir.Application) {
			continue
		}
		uid, err := ownerID(dir.UID, dir.User, lookupUser)
		if err != nil {
			return layout{}, fmt.Errorf("resolve user for %q: %w", dir.Path, err)
		}
		gid, err := ownerID(dir.GID, dir.Group, lookupGroup)
		if err != nil {
			return layout{}, fmt.Errorf("resolve group for %q: %w", dir.Path, err)
		}
		managed[dir.Path] = true
		plan.dirs = append(plan.dirs, managedDirectory{directory{dir.Path, mode}, uid, gid})
	}
	for _, application := range applications {
		if !tags[application] {
			return layout{}, fmt.Errorf("unknown application %q in layout", application)
		}
	}
	if !managed[managedRoot] {
		return layout{}, fmt.Errorf("layout must declare %s", managedRoot)
	}
	for _, path := range source.Shared {
		if !validPath(path) || managedPath(path) || used[path] {
			return layout{}, fmt.Errorf("invalid or duplicate shared directory %q", path)
		}
		used[path], shared[path] = true, true
		plan.shared = append(plan.shared, path)
	}
	permissions, err := resolveSharedPermissions(source.SharedPermissions, shared)
	if err != nil {
		return layout{}, err
	}
	plan.sharedPermissions = permissions
	for _, dir := range plan.dirs {
		if dir.name != managedRoot && !managed[filepath.Dir(dir.name)] {
			return layout{}, fmt.Errorf("missing managed parent directory for %q", dir.name)
		}
	}
	for _, path := range plan.shared {
		if parent := filepath.Dir(path); parent != "." && !shared[parent] {
			return layout{}, fmt.Errorf("missing shared parent directory for %q", path)
		}
	}
	for _, entry := range source.Links {
		if !managedPath(entry.Path) || used[entry.Path] || !managed[filepath.Dir(entry.Path)] || !shared[entry.Target] {
			return layout{}, fmt.Errorf("invalid or duplicate link %q to %q", entry.Path, entry.Target)
		}
		used[entry.Path] = true
		plan.links = append(plan.links, entry)
	}
	sort.Slice(plan.dirs, func(i, j int) bool { return plan.dirs[i].name < plan.dirs[j].name })
	sort.Strings(plan.shared)
	return plan, nil
}

func resolveSharedPermissions(specs []sharedPermissionSpec, shared map[string]bool) (map[string]sharedPermission, error) {
	permissions := make(map[string]sharedPermission)
	for _, spec := range specs {
		if _, duplicate := permissions[spec.Path]; duplicate || !shared[spec.Path] {
			return nil, fmt.Errorf("invalid or duplicate shared directory permissions for %q", spec.Path)
		}
		if spec.User == "" || spec.Group == "" {
			return nil, fmt.Errorf("shared directory %q requires explicit user and group", spec.Path)
		}
		mode, err := directoryMode(spec.Mode)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.Path, err)
		}
		uid, err := ownerID(nil, spec.User, lookupUser)
		if err != nil {
			return nil, fmt.Errorf("resolve user for %q: %w", spec.Path, err)
		}
		gid, err := ownerID(nil, spec.Group, lookupGroup)
		if err != nil {
			return nil, fmt.Errorf("resolve group for %q: %w", spec.Path, err)
		}
		permissions[spec.Path] = sharedPermission{mode, *uid, *gid}
	}
	return permissions, nil
}

func withinParent(root *os.Root, path string, run func(*os.Root, string) error) error {
	parent, name := filepath.Split(path)
	if parent == "" {
		return run(root, name)
	}
	dir, err := bootfile.OpenDir(root, strings.TrimSuffix(parent, "/"))
	if err != nil {
		return err
	}
	defer dir.Close()
	return run(dir, name)
}

func repair(root *os.Root, mount string, uid, gid int, plan layout) error {
	for _, dir := range plan.dirs {
		owner, group := uid, gid
		if dir.uid != nil {
			owner = *dir.uid
		}
		if dir.gid != nil {
			group = *dir.gid
		}
		if err := withinParent(root, dir.name, func(parent *os.Root, name string) error {
			return ensureDirectory(parent, directory{name, dir.mode}, owner, group)
		}); err != nil {
			return fmt.Errorf("prepare %s: %w", dir.name, err)
		}
	}
	for _, path := range plan.shared {
		if err := withinParent(root, path, func(parent *os.Root, name string) error {
			if err := parent.Mkdir(name, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			info, err := parent.Lstat(name)
			if err != nil {
				return err
			}
			if !info.IsDir() {
				return fmt.Errorf("shared path %s is not a directory", path)
			}
			if permission, ok := plan.sharedPermissions[path]; ok {
				return repairDirectoryMetadata(parent, directory{name, permission.mode}, permission.uid, permission.gid)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for _, entry := range plan.links {
		if err := withinParent(root, entry.Path, func(parent *os.Root, name string) error {
			return setLink(parent, name, filepath.Join(mount, entry.Target))
		}); err != nil {
			return fmt.Errorf("prepare link %s: %w", entry.Path, err)
		}
	}
	return nil
}

func (plan layout) verifyWebLayout() error {
	const selection = webParent + "/web-current"
	hasParent := false
	for _, dir := range plan.dirs {
		if dir.name == selection || strings.HasPrefix(dir.name, selection+"/") {
			return fmt.Errorf("web selection reserves %s", selection)
		}
		hasParent = hasParent || dir.name == webParent
	}
	for _, link := range plan.links {
		if link.Path == selection {
			return fmt.Errorf("web selection reserves %s", selection)
		}
	}
	if !hasParent {
		return fmt.Errorf("web selection requires managed directory %s", webParent)
	}
	return nil
}
