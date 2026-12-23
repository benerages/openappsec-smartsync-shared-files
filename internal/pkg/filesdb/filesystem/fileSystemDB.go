// Copyright (C) 2022 Check Point Software Technologies Ltd. All rights reserved.

// Licensed under the Apache License, Version 2.0 (the "License");
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
// Changed in the fork of benerages, see README.md

package filesystem

import (
	"context"
	stderrors "errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"openappsec.io/errors"
	"openappsec.io/log"
	"openappsec.io/smartsync-shared-files/internal/models"
)

const (
	fsBaseConfig = "filesystem_db"
	fsConfigRoot = fsBaseConfig + ".root"
	fsConfigTTL  = fsBaseConfig + ".ttl"

	// SmartSync looks for data with too few sources in the windows of the last 24 hours, and at the end of a window.
	carryOnFile = "/msrv/carry-on.data"
	carryOnTTL  = 28 * time.Hour

	// Files are written here first and then moved, so that nobody reads half a file, and a full disk destroys nothing.
	// What a crash leaves here expires like other temporary files.
	unfinishedDir = ".unfinished"
)

// Adapter for filesystem ops on local drive
type Adapter struct {
	root string
	ttl  time.Duration

	lock sync.Mutex // for moving and removing files, and for expiring
	// the files that will expire; if the time of a file lies in the future, with this time
	expiring map[string]time.Time
}

// Configuration service interface for fetching config
type Configuration interface {
	GetDuration(key string) (time.Duration, error)
	GetString(key string) (string, error)
}

// NewAdapter creates new adapter
func NewAdapter(conf Configuration) (*Adapter, error) {
	root, err := conf.GetString(fsConfigRoot)
	if err != nil {
		return &Adapter{}, err
	}
	ttl, err := conf.GetDuration(fsConfigTTL)
	if err != nil {
		return &Adapter{}, err
	}
	root, err = filepath.Abs(root) // the paths below it are compared with it
	if err != nil {
		return &Adapter{}, err
	}
	err = os.MkdirAll(root, 0755)
	if err != nil {
		return &Adapter{}, err
	}
	a := &Adapter{root: strings.TrimRight(root, "/") + "/", ttl: ttl}
	go a.cleanup()
	return a, nil
}

// cleanup lets the temporary files expire that a previous run has left, and removes empty directories
func (a *Adapter) cleanup() {
	log.Infof("clean up root directory")
	var tempFiles, directories []string
	err := filepath.WalkDir(
		a.root,
		func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				log.Warnf("cleanup skips %v: %v", path, err)
				return nil
			}
			if d.IsDir() {
				if a.mayRemove(path) {
					directories = append(directories, path)
				}
			} else if models.IsTempFile("/" + strings.TrimPrefix(path, a.root)) {
				tempFiles = append(tempFiles, path)
			}
			return nil
		},
	)
	if err != nil {
		log.Warnf("failed to cleanup old temp files: %v", err)
	}
	log.Debug("cleanup list is ready")
	time.Sleep(a.ttl)
	log.Infof("checking %v temporary files", len(tempFiles))
	for _, filePath := range tempFiles {
		a.lock.Lock()
		a.expireLater(filePath)
		a.lock.Unlock()
	}
	for i := len(directories) - 1; i >= 0; i-- { // the inner ones first
		a.lock.Lock()
		_ = os.Remove(directories[i]) // only works if it is empty
		a.lock.Unlock()
	}
}

// mayRemove returns whether a directory goes when it is empty: not the root, nor what belongs to the file system or to
// writeUnfinished, which does not hold the lock
func (a *Adapter) mayRemove(dir string) bool {
	return len(dir) > len(a.root) && dir != a.root+unfinishedDir && dir != a.root+"lost+found"
}

// expireLater removes a file when its time to live is over, counted from the last time it was written.
// The caller holds the lock.
func (a *Adapter) expireLater(path string) {
	if _, ok := a.expiring[path]; ok {
		return // the running check sees the new time
	}
	if a.expiring == nil {
		a.expiring = map[string]time.Time{}
	}
	a.expiring[path] = time.Time{}
	go func() {
		for {
			wait := a.removeExpired(path)
			if wait <= 0 {
				return
			}
			time.Sleep(wait)
		}
	}()
}

// timeToLive returns how long to keep a temporary file
func (a *Adapter) timeToLive(path string) time.Duration {
	if strings.HasSuffix(path, carryOnFile) {
		return max(a.ttl, carryOnTTL)
	}
	return a.ttl
}

// removeExpired removes a file if its time to live is over, otherwise it returns the time to wait
func (a *Adapter) removeExpired(path string) time.Duration {
	a.lock.Lock()
	defer a.lock.Unlock()
	info, err := os.Stat(path)
	if err == nil {
		ttl, age := a.timeToLive(path), time.Since(info.ModTime())
		if age < 0 { // the clock was set back, so the time counts from now
			if !a.expiring[path].Equal(info.ModTime()) {
				a.expiring[path] = info.ModTime()
				return ttl
			}
		} else if age < ttl {
			return ttl - age
		}
		log.Debugf("ttl expired for file: %v", path)
		err = os.Remove(path)
	}
	if err != nil && !os.IsNotExist(err) {
		log.Warnf("failed to remove file %v. err: %v", path, err)
	}
	delete(a.expiring, path)
	for dir := filepath.Dir(path); a.mayRemove(dir); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil {
			break // not empty
		}
	}
	return 0
}

// fullPath returns the path in the file system for a path of a request
func (a *Adapter) fullPath(path string) (string, error) {
	clean := filepath.Clean(strings.TrimLeft(path, "/"))
	if !filepath.IsLocal(clean) || strings.HasPrefix(clean+"/", unfinishedDir+"/") {
		return "", errors.Errorf("invalid path %q", path).SetClass(errors.ClassNotFound)
	}
	if clean == "." {
		return a.root, nil
	}
	if strings.HasSuffix(path, "/") { // all of a directory
		clean += "/"
	}
	return a.root + clean, nil
}

// withPrefix returns the files and directories whose paths start like this
func (a *Adapter) withPrefix(fullPrefix string) ([]string, error) {
	end := strings.LastIndex(fullPrefix, "/") + 1
	dir, start := fullPrefix[:end], fullPrefix[end:]
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) || stderrors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var matches []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), start) && dir+entry.Name() != a.root+unfinishedDir {
			matches = append(matches, dir+entry.Name())
		}
	}
	return matches, nil
}

// GetFilesList return a list of files with their last modified time
func (a *Adapter) GetFilesList(ctx context.Context, pathPrefix string) ([]models.FileMetadata, error) {
	log.WithContext(ctx).Infof("list files with prefix: %v", pathPrefix)
	fullPrefix, err := a.fullPath(pathPrefix)
	if err != nil {
		return []models.FileMetadata{}, err
	}
	matches, err := a.withPrefix(fullPrefix)
	if err != nil {
		return []models.FileMetadata{}, err
	}
	log.WithContext(ctx).Infof("matched: %v", matches)
	var files []models.FileMetadata
	for _, match := range matches {
		log.WithContext(ctx).Debugf("walk dir: %v", match)
		err = filepath.WalkDir(
			match,
			func(path string, d fs.DirEntry, err error) error {
				if os.IsNotExist(err) {
					return nil // expired in the meantime
				}
				// only below what was asked for; without d not even the kind of the match is known
				if os.IsPermission(err) && d != nil && path != fullPrefix {
					log.WithContext(ctx).Warnf("list skips %v: %v", path, err) // such as lost+found
					return nil
				}
				if err != nil {
					return err
				}
				if d.IsDir() {
					return nil
				}
				fileInfo, err := d.Info()
				if os.IsNotExist(err) {
					return nil
				}
				if err != nil {
					return err
				}
				log.WithContext(ctx).Debugf("adding file: %v to response", path)
				path = path[len(a.root):]
				log.WithContext(ctx).Infof("%v", path)
				files = append(files, models.FileMetadata{Path: path, LastModified: fileInfo.ModTime()})
				return nil
			},
		)
		if err != nil {
			return []models.FileMetadata{}, err
		}
	}
	return files, nil
}

// GetFile return file content
func (a *Adapter) GetFile(ctx context.Context, path string) ([]byte, error) {
	log.WithContext(ctx).Debugf("get file: %v", path)
	fullPath, err := a.fullPath(path)
	if err != nil {
		return []byte{}, err
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			log.WithContext(ctx).Warnf("file %v not found", path)
			err = errors.Wrap(err, "file not found").SetClass(errors.ClassNotFound)
		} else {
			log.WithContext(ctx).Errorf("failed to read file %v", path)
		}
		return []byte{}, err
	}
	log.WithContext(ctx).Debugf("got file, file length %v", len(data))
	return data, nil
}

// PutFile write a file, set ttl if isTemp is true
func (a *Adapter) PutFile(ctx context.Context, path string, content []byte, isTemp bool) error {
	log.WithContext(ctx).Debugf("put file: %v, length: %v", path, len(content))

	fullPath, err := a.fullPath(path)
	if err != nil {
		return err
	}
	unfinished, err := a.writeUnfinished(content, !isTemp)
	if err != nil {
		log.WithContext(ctx).Errorf("failed to write file: %v", err)
		return err
	}
	a.lock.Lock() // so that the directory is not removed in between
	defer a.lock.Unlock()
	err = os.MkdirAll(filepath.Dir(fullPath), 0750)
	if err == nil {
		err = os.Rename(unfinished, fullPath)
	}
	if err != nil {
		_ = os.Remove(unfinished)
		log.WithContext(ctx).Errorf("failed to put file: %v", err)
		return err
	}
	if isTemp {
		a.expireLater(fullPath)
	}
	return nil
}

// writeUnfinished writes a new file and returns its path; if that fails, nothing is left
func (a *Adapter) writeUnfinished(content []byte, sync bool) (string, error) {
	dir := a.root + unfinishedDir
	file, err := os.CreateTemp(dir, "*")
	if os.IsNotExist(err) {
		if err = os.MkdirAll(dir, 0750); err == nil {
			file, err = os.CreateTemp(dir, "*")
		}
	}
	if err != nil {
		return "", err
	}
	_, err = file.Write(content)
	if err == nil {
		err = file.Chmod(0644)
	}
	if err == nil && sync {
		err = file.Sync() // a state must also survive a power failure
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}
