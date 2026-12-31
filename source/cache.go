package main

import (
	"bufio"
	"crypto/md5"
	"encoding/gob"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"ahoy"
)

// FileCache stores cached parsing results for a single file
type FileCache struct {
	Path        string
	ModTime     time.Time
	Size        int64
	Checksum    string
	AST         *ahoy.ASTNode
	Content     string
	ProgramName string
	// SemanticErrors must be cached alongside the AST: a cache hit skips the
	// parse, and therefore skips validation too. Without this, compiling with
	// -cache would silently drop every diagnostic after the first run.
	SemanticErrors []ahoy.ParseError
	LexicalErrors  []ahoy.ParseError
	// Tokens is the parsed token stream. Cached so a per-file validation
	// cache miss never has to tokenize unchanged files again.
	Tokens []ahoy.Token
}

// CHeaderCache stores cached C header parsing results
type CHeaderCache struct {
	Path     string
	ModTime  time.Time
	Size     int64
	Checksum string
	Info     *ahoy.CHeaderInfo
}

// BuildCache manages the incremental build cache
type BuildCache struct {
	CacheDir    string
	ProgramName string                   // Name of the program being cached
	Files       map[string]*FileCache    // path -> cache entry
	CHeaders    map[string]*CHeaderCache // path -> C header cache entry
	// Validation caches one whole-program semantic pass: fingerprint ->
	// per-file diagnostics. A file's errors can depend on names declared in
	// any other file, so per-file reuse is unsound on its own; the
	// fingerprint covers every input, and only an exact match reuses.
	Validation *ValidationCache
	// FileValidations reuses one file's semantic diagnostics when its
	// content and the program's symbol table context are unchanged, even if
	// another file's body changed.
	FileValidations map[string]FileValidationEntry
	Enabled         bool
	dirty           bool          // true when Files/CHeaders/Validation changed since load
	CacheTime       time.Duration // Total time spent on cache operations
	CacheHits       int           // Number of cache hits
	CacheMisses     int           // Number of cache misses
	mu              sync.RWMutex  // Protects concurrent access to cache
}

// ValidationCache records the diagnostics of one whole-program validation
// pass, keyed by the fingerprint of every input that pass depended on (see
// validationFingerprint in main.go). A nil Errors map means nothing stored;
// a present per-file entry (even nil/empty) means that file validated clean.
type ValidationCache struct {
	Fingerprint string
	Errors      map[string][]ahoy.ParseError // file path -> diagnostics
}

// FileValidationEntry is one file's cached semantic diagnostics.
type FileValidationEntry struct {
	Key    string
	Errors []ahoy.ParseError
}

// GetValidation returns the cached diagnostics when fingerprint matches the
// stored pass exactly.
func (bc *BuildCache) GetValidation(fingerprint string) (map[string][]ahoy.ParseError, bool) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	if !bc.Enabled || bc.Validation == nil || bc.Validation.Fingerprint != fingerprint {
		return nil, false
	}
	return bc.Validation.Errors, true
}

// SetValidation stores a whole-program validation result for later reuse.
func (bc *BuildCache) SetValidation(fingerprint string, errors map[string][]ahoy.ParseError) {
	if !bc.Enabled {
		return
	}
	bc.mu.Lock()
	bc.Validation = &ValidationCache{Fingerprint: fingerprint, Errors: errors}
	bc.dirty = true
	bc.mu.Unlock()
}

// NewBuildCache creates a new build cache
func NewBuildCache(enabled bool) *BuildCache {
	cacheDir := getCacheDir()

	bc := &BuildCache{
		CacheDir:        cacheDir,
		Files:           make(map[string]*FileCache),
		CHeaders:        make(map[string]*CHeaderCache),
		FileValidations: make(map[string]FileValidationEntry),
		Enabled:         enabled,
	}

	// Don't load here - wait until SetProgramName is called
	return bc
}

// SetProgramName sets the program name and loads the program-specific cache
func (bc *BuildCache) SetProgramName(name string) {
	if name == "" {
		name = "default"
	}
	bc.ProgramName = name
	if bc.Enabled {
		bc.load()
	}
}

// getCacheDir returns the cache directory path
func getCacheDir() string {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return ".ahoy_cache"
	}
	return filepath.Join(homeDir, ".cache", "ahoy", "build")
}

// GetFileValidation returns a file's cached diagnostics when its key matches.
func (bc *BuildCache) GetFileValidation(path, key string) ([]ahoy.ParseError, bool) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	if !bc.Enabled || bc.FileValidations == nil {
		return nil, false
	}
	entry, ok := bc.FileValidations[path]
	if !ok || entry.Key != key {
		return nil, false
	}
	return entry.Errors, true
}

func (bc *BuildCache) SetFileValidation(path, key string, errs []ahoy.ParseError) {
	if !bc.Enabled {
		return
	}
	bc.mu.Lock()
	if bc.FileValidations == nil {
		bc.FileValidations = make(map[string]FileValidationEntry)
	}
	bc.FileValidations[path] = FileValidationEntry{Key: key, Errors: errs}
	bc.dirty = true
	bc.mu.Unlock()
}

// CacheData is the structure saved to disk
type CacheData struct {
	Files           map[string]*FileCache
	CHeaders        map[string]*CHeaderCache
	Validation      *ValidationCache
	FileValidations map[string]FileValidationEntry
}

// cacheFormatVersion is bumped whenever the shape of the cached data changes,
// so entries written by an older compiler are never read back. v2 added
// PackageFile.SemanticErrors: without this, an existing v1 cache would decode
// with empty diagnostics and silently skip semantic validation.
// v3 added the whole-program Validation cache.
// v4 added the generic-function AST fields (HasGenerics/GenericVar); without
// the bump an older cached AST would decode them as zero and generic calls
// would skip monomorphization.
// v5 added FileCache.Tokens and per-file FileValidations.
const cacheFormatVersion = 7

// getCacheFileName returns the cache file name for the current program
func (bc *BuildCache) getCacheFileName() string {
	name := bc.ProgramName
	if name == "" {
		name = "default"
	}
	return fmt.Sprintf("%s_v%d_cache.gob", name, cacheFormatVersion)
}

// load loads the cache from disk
func (bc *BuildCache) load() {
	if !bc.Enabled {
		return
	}

	cacheFile := filepath.Join(bc.CacheDir, bc.getCacheFileName())
	file, err := os.Open(cacheFile)
	if err != nil {
		// Cache doesn't exist yet, that's fine
		return
	}
	defer file.Close()

	var data CacheData
	decoder := gob.NewDecoder(bufio.NewReaderSize(file, 1<<20))
	if err := decoder.Decode(&data); err != nil {
		// Cache corrupted, clear it
		bc.Files = make(map[string]*FileCache)
		bc.CHeaders = make(map[string]*CHeaderCache)
		bc.dirty = true // rewrite a clean cache next save
		return
	}

	if data.Files != nil {
		bc.Files = data.Files
	}
	if data.CHeaders != nil {
		bc.CHeaders = data.CHeaders
	}
	if data.Validation != nil {
		bc.Validation = data.Validation
	}
	if data.FileValidations != nil {
		bc.FileValidations = data.FileValidations
	}
	bc.dirty = false
}

// save saves the cache to disk
func (bc *BuildCache) save() {
	if !bc.Enabled {
		return
	}

	// Create cache directory if needed
	if err := os.MkdirAll(bc.CacheDir, 0755); err != nil {
		return
	}

	cacheFile := filepath.Join(bc.CacheDir, bc.getCacheFileName())
	file, err := os.Create(cacheFile)
	if err != nil {
		return
	}
	defer file.Close()

	data := CacheData{
		Files:           bc.Files,
		CHeaders:        bc.CHeaders,
		Validation:      bc.Validation,
		FileValidations: bc.FileValidations,
	}
	w := bufio.NewWriterSize(file, 1<<20)
	encoder := gob.NewEncoder(w)
	encoder.Encode(data)
	_ = w.Flush()
}

// computeChecksum computes MD5 checksum of content
func computeChecksum(content string) string {
	hash := md5.Sum([]byte(content))
	return hex.EncodeToString(hash[:])
}

// IsFileChanged checks if a file has changed since it was cached
func (bc *BuildCache) IsFileChanged(filePath string) bool {
	if !bc.Enabled {
		return true
	}

	absPath, err := filepath.Abs(filePath)
	if err != nil {
		return true
	}

	// Files is written by CacheFile under bc.mu; directory loads call this on
	// several goroutines, so the lookup must take the same lock. Without it a
	// concurrent -cache build can panic with "concurrent map read and map
	// write" or silently read a torn map.
	bc.mu.RLock()
	cached, exists := bc.Files[absPath]
	bc.mu.RUnlock()
	if !exists {
		return true
	}

	// Get current file info
	info, err := os.Stat(absPath)
	if err != nil {
		return true
	}

	// Quick check: mod time and size
	if info.ModTime() != cached.ModTime || info.Size() != cached.Size {
		return true
	}

	return false
}

// GetCachedFile returns cached parsing result if valid
func (bc *BuildCache) GetCachedFile(filePath string) (*PackageFile, bool) {
	start := time.Now()
	defer func() {
		bc.mu.Lock()
		bc.CacheTime += time.Since(start)
		bc.mu.Unlock()
	}()

	if !bc.Enabled {
		return nil, false
	}

	absPath, err := filepath.Abs(filePath)
	if err != nil {
		bc.mu.Lock()
		bc.CacheMisses++
		bc.mu.Unlock()
		return nil, false
	}

	if bc.IsFileChanged(absPath) {
		bc.mu.Lock()
		bc.CacheMisses++
		bc.mu.Unlock()
		return nil, false
	}

	bc.mu.RLock()
	cached := bc.Files[absPath]
	bc.mu.RUnlock()

	if cached == nil || cached.AST == nil {
		bc.mu.Lock()
		bc.CacheMisses++
		bc.mu.Unlock()
		return nil, false
	}

	// Verify checksum by reading current file content
	content, err := os.ReadFile(absPath)
	if err != nil {
		bc.mu.Lock()
		bc.CacheMisses++
		bc.mu.Unlock()
		return nil, false
	}

	currentChecksum := computeChecksum(string(content))
	if currentChecksum != cached.Checksum {
		bc.mu.Lock()
		bc.CacheMisses++
		bc.mu.Unlock()
		return nil, false
	}

	bc.mu.Lock()
	bc.CacheHits++
	bc.mu.Unlock()

	return &PackageFile{
		Path:           cached.Path,
		ProgramName:    cached.ProgramName,
		AST:            cached.AST,
		Content:        cached.Content,
		SemanticErrors: cached.SemanticErrors,
		LexicalErrors:  cached.LexicalErrors,
		Tokens:         cached.Tokens,
	}, true
}

// CacheFile stores a parsed file in the cache
func (bc *BuildCache) CacheFile(pf *PackageFile) {
	if !bc.Enabled || pf == nil {
		return
	}

	absPath, err := filepath.Abs(pf.Path)
	if err != nil {
		return
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return
	}

	bc.mu.Lock()
	bc.Files[absPath] = &FileCache{
		Path:           absPath,
		ModTime:        info.ModTime(),
		Size:           info.Size(),
		Checksum:       computeChecksum(pf.Content),
		AST:            pf.AST,
		Content:        pf.Content,
		ProgramName:    pf.ProgramName,
		SemanticErrors: pf.SemanticErrors,
		LexicalErrors:  pf.LexicalErrors,
		Tokens:         pf.Tokens,
	}
	bc.dirty = true
	bc.mu.Unlock()
}

// GetCachedCHeader returns cached C header parsing result if valid
func (bc *BuildCache) GetCachedCHeader(headerPath string) (*ahoy.CHeaderInfo, bool) {
	start := time.Now()
	defer func() {
		bc.mu.Lock()
		bc.CacheTime += time.Since(start)
		bc.mu.Unlock()
	}()

	if !bc.Enabled {
		return nil, false
	}

	absPath, err := filepath.Abs(headerPath)
	if err != nil {
		return nil, false
	}

	bc.mu.RLock()
	cached, exists := bc.CHeaders[absPath]
	bc.mu.RUnlock()

	if !exists || cached == nil || cached.Info == nil {
		return nil, false
	}

	// Get current file info
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, false
	}

	// Quick check: mod time and size
	if info.ModTime() != cached.ModTime || info.Size() != cached.Size {
		return nil, false
	}

	// Verify content as well. Editing a header and restoring its timestamp and
	// size must not serve stale signatures to code generation.
	content, err := os.ReadFile(absPath)
	if err != nil || computeChecksum(string(content)) != cached.Checksum {
		return nil, false
	}

	bc.mu.Lock()
	bc.CacheHits++
	bc.mu.Unlock()

	return cached.Info, true
}

// CacheCHeader stores a parsed C header in the cache
func (bc *BuildCache) CacheCHeader(headerPath string, info *ahoy.CHeaderInfo) {
	if !bc.Enabled || info == nil {
		return
	}

	absPath, err := filepath.Abs(headerPath)
	if err != nil {
		return
	}

	fileInfo, err := os.Stat(absPath)
	if err != nil {
		return
	}

	// Read file content for checksum
	content, err := os.ReadFile(absPath)
	if err != nil {
		return
	}

	bc.mu.Lock()
	bc.CHeaders[absPath] = &CHeaderCache{
		Path:     absPath,
		ModTime:  fileInfo.ModTime(),
		Size:     fileInfo.Size(),
		Checksum: computeChecksum(string(content)),
		Info:     info,
	}
	bc.dirty = true
	bc.mu.Unlock()
}

// GetCacheTime returns the total time spent on cache operations
func (bc *BuildCache) GetCacheTime() time.Duration {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return bc.CacheTime
}

// GetCacheStats returns cache hit/miss statistics
func (bc *BuildCache) GetCacheStats() (hits, misses int) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return bc.CacheHits, bc.CacheMisses
}

// SaveAndClose saves the cache when it changed and cleans up.
func (bc *BuildCache) SaveAndClose() {
	bc.mu.RLock()
	dirty := bc.dirty
	bc.mu.RUnlock()
	if !dirty {
		return
	}
	bc.save()
}

// Clear clears all cached data
func (bc *BuildCache) Clear() {
	bc.mu.Lock()
	bc.Files = make(map[string]*FileCache)
	bc.CHeaders = make(map[string]*CHeaderCache)
	bc.dirty = false
	bc.mu.Unlock()
	if bc.CacheDir != "" {
		// Must match the name save()/load() use, otherwise Clear() removes a
		// file that was never written and the cache survives.
		cacheFile := filepath.Join(bc.CacheDir, bc.getCacheFileName())
		os.Remove(cacheFile)
	}
}

// PrintStats prints cache statistics
func (bc *BuildCache) PrintStats() {
	if !bc.Enabled {
		fmt.Println("Incremental build cache: disabled")
		return
	}

	bc.mu.RLock()
	defer bc.mu.RUnlock()
	fmt.Printf("Incremental build cache: %d files, %d headers cached\n", len(bc.Files), len(bc.CHeaders))
}

// Global cache instance
var buildCache *BuildCache

// InitBuildCache initializes the global build cache
func InitBuildCache(enabled bool) {
	buildCache = NewBuildCache(enabled)
}

// GetBuildCache returns the global build cache
func GetBuildCache() *BuildCache {
	if buildCache == nil {
		buildCache = NewBuildCache(false)
	}
	return buildCache
}
