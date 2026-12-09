package routes

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
)

const (
	publicMaxBATLines        = 1024
	publicMaxBATParts        = 32
	publicMaxMultipartRoutes = 10000
)

type publicBATPart struct {
	publicFile
	Routes int `json:"routes"`
}

type publicMultipart struct {
	Parts         []publicBATPart `json:"parts"`
	Routes        int             `json:"routes"`
	ContentSHA256 string          `json:"contentSha256"`
	IP            publicFile      `json:"ip"`
}

func validatePublicMultipart(m *publicMultipart, fixed publicService, bundle builtin) error {
	if m == nil {
		return nil
	}
	if len(m.Parts) < 2 || len(m.Parts) > publicMaxBATParts || m.Routes <= bundle.MaxRoutes ||
		m.Routes > publicMaxMultipartRoutes || !isHex64(m.ContentSHA256) {
		return errors.New("недопустимое количество BAT-частей или маршрутов")
	}
	ip := publicFile{Path: "multipart/" + fixed.Files.IP.Path}
	if !validPublicFile(m.IP, ip, publicCatalogMaxText) {
		return errors.New("некорректный IP-файл BAT-комплекта")
	}
	prefix := "multipart/" + strings.TrimSuffix(fixed.Files.BAT.Path, ".bat")
	total, size := 0, 0
	for i, part := range m.Parts {
		want := publicFile{Path: fmt.Sprintf("%s_part%d.bat", prefix, i+1)}
		if !validPublicFile(part.publicFile, want, bundle.MaxSourceBytes) ||
			part.Routes < 1 || part.Routes > bundle.MaxRoutes || part.Routes > publicMaxBATLines {
			return fmt.Errorf("некорректная BAT-часть %d", i+1)
		}
		total += part.Routes
		size += part.Bytes
	}
	if total != m.Routes || size > bundle.MaxSourceBytes {
		return errors.New("общий размер или количество маршрутов BAT-комплекта не совпадает с ограничениями")
	}
	return nil
}

func (m *publicMultipart) source(updated string) catalogSource {
	encoded, _ := json.Marshal(m)
	src := catalogSource{Commit: sha256Hex(encoded)[:40], Date: updated + "T00:00:00Z",
		PublicPath: m.Parts[0].Path, MultipartRoutes: m.Routes, MultipartSHA: m.ContentSHA256}
	for _, part := range m.Parts {
		src.Files = append(src.Files, sourceRef{Name: path.Base(part.Path), Size: part.Bytes, SHA256: part.SHA256,
			PublicPath: part.Path, Routes: part.Routes})
	}
	return src
}

func (s catalogSource) publicFilePath(ref sourceRef) string {
	if ref.PublicPath != "" {
		return ref.PublicPath
	}
	return s.PublicPath
}

func (s catalogSource) matchesCheckedFiles(checked []sourceRef) bool {
	if len(s.Files) != len(checked) {
		return false
	}
	for i, want := range s.Files {
		have := checked[i]
		if have.Name != want.Name || have.Size != want.Size || have.SHA256 != want.SHA256 {
			return false
		}
	}
	return true
}

type staticRouteCapacityError struct {
	message string
}

func (e *staticRouteCapacityError) Error() string {
	return "ROUTES_PLAN_STATIC_ROUTE_CAPACITY\n" + e.message
}

func staticRouteCapacityMessage(err error) string {
	var capacity *staticRouteCapacityError
	if errors.As(err, &capacity) {
		return capacity.message
	}
	return "Не удалось проверить общий лимит статических маршрутов."
}

func checkStaticRouteCapacity(config obj, multipart bool, existing, additions int) (obj, error) {
	value, configured := config["maxStaticRoutes"]
	if additions == 0 || !multipart && !configured {
		return nil, nil
	}
	limit, valid := intOf(value)
	if !valid || limit <= 0 {
		return nil, &staticRouteCapacityError{"Для добавления BAT-комплекта требуется проверенный общий лимит статических маршрутов роутера."}
	}
	// The native transaction adds every new route before it removes obsolete
	// routes. The peak therefore includes external routes and all old routes.
	peak := existing + additions
	if peak > limit {
		return nil, &staticRouteCapacityError{fmt.Sprintf(
			"Набор превышает общий лимит статических маршрутов роутера: %d при установке, лимит %d.", peak, limit)}
	}
	return obj{"limit": limit, "existing": existing, "additions": additions, "peak": peak}, nil
}
