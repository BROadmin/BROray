package routes

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	publicCatalogSite        = "https://routes.brovibe.cloud"
	publicCatalogRepo        = "BROadmin/route-catalog"
	publicCatalogBranch      = "catalog-data"
	publicCatalogMirror      = "https://raw.githubusercontent.com/" + publicCatalogRepo + "/" + publicCatalogBranch
	publicCatalogPinned      = "e076e6d02d9fd07a9275bdf54493381e40d05214"
	publicCatalogMaxManifest = 6 << 20
	publicCatalogMaxText     = 64 * 1024
)

//go:embed sources/public-catalog-manifest.json
var publicCatalogSeed []byte

var publicSlug = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

type publishedCatalog struct {
	site, mirror string
	refreshMu    sync.Mutex
	lastRefresh  time.Time
	siteRetry    atomic.Int64
	lastOrigin   atomic.Pointer[string]
	manifest     atomic.Pointer[publicManifest]
}

type publicFile struct {
	Path   string `json:"path"`
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type publicService struct {
	ID, Region, Slug, Updated string
	Files                     struct {
		BAT     publicFile `json:"bat"`
		Domains publicFile `json:"domains"`
		IP      publicFile `json:"ip"`
	}
	Multipart *publicMultipart `json:"multipart,omitempty"`
	Sources   []struct {
		Provider, URL, SHA256 string
	}
}

type publicManifest struct {
	Schema   int
	Version  string
	Services publicServiceRows
}

// The public site can add services independently of the approved BROray card
// roster. Decode one row at a time and retain only rows with approved IDs.
type publicServiceRows []publicService

func (rows *publicServiceRows) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
		return errors.New("некорректный список опубликованных наборов")
	}
	for decoder.More() {
		var row publicService
		if err := decoder.Decode(&row); err != nil {
			return err
		}
		if isBuiltinID(row.ID) {
			*rows = append(*rows, row)
		}
	}
	_, err := decoder.Token()
	return err
}

func decodePublicManifest(body []byte) (publicManifest, error) {
	var manifest publicManifest
	if len(body) > publicCatalogMaxManifest || json.Unmarshal(body, &manifest) != nil ||
		manifest.Schema != 1 || len(manifest.Version) != 16 || !isHexN(manifest.Version) {
		return publicManifest{}, errors.New("некорректный манифест BAT-каталога")
	}
	return manifest, nil
}

func validatePublicManifest(body []byte) (publicManifest, error) {
	manifest, err := decodePublicManifest(body)
	if err != nil {
		return publicManifest{}, err
	}
	seed, err := decodePublicManifest(publicCatalogSeed)
	if err != nil {
		return publicManifest{}, err
	}
	approved := make(map[string]publicService, len(seed.Services))
	for _, row := range seed.Services {
		approved[row.ID] = row
	}
	for _, row := range manifest.Services {
		fixed, exists := approved[row.ID]
		bundle, active := findBuiltin(row.ID)
		if !exists || !active || row.Region != fixed.Region || row.Slug != fixed.Slug ||
			!publicSlug.MatchString(row.Slug) {
			return publicManifest{}, fmt.Errorf("неизвестный или повторный BAT-набор %q", row.ID)
		}
		delete(approved, row.ID)
		bat := row.Files.BAT
		if !validPublicFile(bat, fixed.Files.BAT, bundle.MaxSourceBytes) ||
			!validPublicFile(row.Files.Domains, fixed.Files.Domains, publicCatalogMaxText) ||
			!validPublicFile(row.Files.IP, fixed.Files.IP, publicCatalogMaxText) {
			return publicManifest{}, fmt.Errorf("некорректно описаны файлы маршрутов %s", row.ID)
		}
		if err := validatePublicMultipart(row.Multipart, fixed, bundle); err != nil {
			return publicManifest{}, fmt.Errorf("некорректный комплект BAT %s: %w", row.ID, err)
		}
		if _, err := time.Parse(time.DateOnly, row.Updated); err != nil {
			return publicManifest{}, fmt.Errorf("некорректная дата BAT-набора %s", row.ID)
		}
		providers := map[string]bool{}
		for _, source := range row.Sources {
			u, err := url.Parse(source.URL)
			if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
				!publicSlug.MatchString(source.Provider) || !isHex64(source.SHA256) {
				return publicManifest{}, fmt.Errorf("некорректные сведения об источнике %s", row.ID)
			}
			providers[source.Provider] = true
		}
		if len(providers) < 2 {
			return publicManifest{}, fmt.Errorf("у BAT-набора %s меньше двух источников", row.ID)
		}
	}
	if len(approved) != 0 || len(manifest.Services) != len(builtins) {
		return publicManifest{}, errors.New("опубликованы не все утверждённые BAT-наборы")
	}
	return manifest, nil
}

func validPublicFile(file, fixed publicFile, limit int) bool {
	return file.Path != "" && file.Path == fixed.Path && safeSourceName(path.Base(file.Path)) &&
		file.Bytes > 0 && file.Bytes <= limit && isHex64(file.SHA256)
}

func (e *engine) publishedManifestFile() string { return e.p("published-bat-catalog.json") }

func (e *engine) loadPublishedListing() error {
	manifest, err := validatePublicManifest(publicCatalogSeed)
	if err != nil {
		return err
	}
	if body, err := os.ReadFile(e.publishedManifestFile()); err == nil {
		if cached, err := validatePublicManifest(body); err == nil {
			manifest = cached
		}
	}
	// A repeated prepare must preserve a concurrent refresh.
	e.published.manifest.CompareAndSwap(nil, &manifest)
	return nil
}

func (e *engine) publicListing() publicManifest {
	return *e.published.manifest.Load()
}

func (m publicManifest) service(id string) publicService {
	for _, row := range m.Services {
		if row.ID == id {
			return row
		}
	}
	return publicService{}
}

func (s publicService) source() catalogSource {
	if s.ID == "" {
		return catalogSource{}
	}
	if s.Multipart != nil {
		return s.Multipart.source(s.Updated)
	}
	bat := s.Files.BAT
	return catalogSource{
		Commit: bat.SHA256[:40], Date: s.Updated + "T00:00:00Z", PublicPath: bat.Path,
		Files: []sourceRef{{Name: path.Base(bat.Path), Size: bat.Bytes, SHA256: bat.SHA256}},
	}
}

func (s publicService) originCount() int {
	providers := map[string]bool{}
	for _, source := range s.Sources {
		providers[source.Provider] = true
	}
	return len(providers)
}

func (e *engine) publicGet(ctx context.Context, file string, limit int, validate func([]byte) error) ([]byte, string, error) {
	transport := e.published
	client := *e.http
	// Both publication hosts serve the files directly. Refuse redirects to
	// keep HTTP and other origins outside the approved delivery endpoints.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	get := func(base string, timeout time.Duration) ([]byte, error) {
		request, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		body, err := httpGet(request, &client, base+"/"+file, limit)
		if err != nil {
			return nil, err
		}
		return body, validate(body)
	}
	var siteErr error
	if !time.Now().Before(time.Unix(0, transport.siteRetry.Load())) {
		var body []byte
		body, siteErr = get(transport.site, 4*time.Second)
		if siteErr == nil {
			return body, "site", nil
		}
		transport.siteRetry.Store(time.Now().Add(time.Minute).UnixNano())
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	body, err := get(transport.mirror, 13*time.Second)
	if err == nil {
		return body, "github", nil
	}
	if siteErr != nil {
		return nil, "", fmt.Errorf("сайт: %v, GitHub: %w", siteErr, err)
	}
	return nil, "", fmt.Errorf("GitHub: %w", err)
}

func (e *engine) publicBAT(ctx context.Context, src catalogSource, ref sourceRef) ([]byte, error) {
	return e.readPublicFile(ctx, publicFile{Path: src.publicFilePath(ref), Bytes: ref.Size, SHA256: ref.SHA256})
}

func (e *engine) readPublicFile(ctx context.Context, file publicFile) ([]byte, error) {
	body, _, err := e.publicGet(ctx, file.Path, file.Bytes, func(body []byte) error {
		if len(body) != file.Bytes || sha256Hex(body) != file.SHA256 {
			return errors.New("размер или SHA-256 файла не совпал с манифестом")
		}
		return nil
	})
	return body, err
}

func (e *engine) refreshPublishedForCard(ctx context.Context) {
	e.published.refreshMu.Lock()
	defer e.published.refreshMu.Unlock()
	if time.Since(e.published.lastRefresh) >= time.Minute {
		_, _, _, _ = e.refreshPublished(ctx)
	}
}

func (e *engine) refreshPublished(ctx context.Context) (string, string, map[string]string, error) {
	e.published.lastRefresh = time.Now()
	var manifest publicManifest
	_, origin, err := e.publicGet(ctx, "manifest.json", publicCatalogMaxManifest, func(body []byte) error {
		var err error
		manifest, err = validatePublicManifest(body)
		return err
	})
	if err != nil {
		return "", "", nil, err
	}
	current := e.publicListing()
	if current.Version != manifest.Version || !fileExists(e.publishedManifestFile()) {
		if err := writeObj(e.publishedManifestFile(), manifest); err != nil {
			return "", "", nil, err
		}
	}
	e.published.manifest.Store(&manifest)
	e.published.lastOrigin.Store(&origin)
	var date string
	for _, row := range manifest.Services {
		if strings.Compare(row.Updated, date) > 0 {
			date = row.Updated
		}
	}
	return manifest.Version, date + "T00:00:00Z", nil, nil
}
