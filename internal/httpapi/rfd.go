package httpapi

import (
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/labstack/echo/v5"
)

// rfdSafeExtensions 는 Spring AbstractMessageConverterMethodProcessor 의 WHITELISTED_EXTENSIONS 다.
var rfdSafeExtensions = map[string]bool{"txt": true, "text": true, "yml": true, "properties": true, "csv": true, "json": true, "xml": true,
	"atom": true, "rss": true, "png": true, "jpe": true, "jpeg": true, "jpg": true, "gif": true, "wbmp": true, "bmp": true}

// springRFD 는 Spring MVC 의 RFD(reflected file download) 막기와 같다: 경로 마지막 조각에 안전하지 않은 확장자가 있으면
// (예: /node-groups/bad.name) 본문 있는 응답에 Content-Disposition: inline;filename=f.txt 를 붙인다. 1xx·3xx·204 는 빼고, 오류 응답에도 붙는다.
func springRFD() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			if req := c.Request(); req.Method != http.MethodHead && !rfdSafe(req.URL.EscapedPath()) {
				if r, _ := echo.UnwrapResponse(c.Response()); r != nil {
					r.Before(func() {
						if s := r.Status; ((s >= 200 && s < 300) || s >= 400) && s != http.StatusNoContent && r.Header().Get("Content-Disposition") == "" {
							r.Header().Set("Content-Disposition", "inline;filename=f.txt")
						}
					})
				}
			}
			return next(c)
		}
	}
}

// rfdSafe 는 Spring addContentDispositionHeader 의 판단이다. 경로 매개변수(;…)의 확장자도 본다.
func rfdSafe(rawPath string) bool {
	filename := rawPath[strings.LastIndex(rawPath, "/")+1:]
	params := ""
	if i := strings.Index(filename, ";"); i >= 0 {
		filename, params = filename[:i], filename[i:]
	}
	decoded := func(s string) string {
		if d, err := url.PathUnescape(s); err == nil {
			return d
		}
		return s
	}
	return rfdSafeExtension(extensionOf(decoded(filename))) && rfdSafeExtension(extensionOf(decoded(params)))
}

// extensionOf 는 Spring StringUtils.getFilenameExtension 이다.
func extensionOf(path string) string {
	dot := strings.LastIndex(path, ".")
	if dot < 0 || strings.LastIndex(path, "/") > dot {
		return ""
	}
	return path[dot+1:]
}

func rfdSafeExtension(ext string) bool {
	if strings.TrimSpace(ext) == "" {
		return true
	}
	ext = strings.ToLower(ext)
	if rfdSafeExtensions[ext] {
		return true
	}
	// Spring safeMediaType: audio·image·video 이거나 +xml
	t, _, _ := strings.Cut(mime.TypeByExtension("."+ext), ";")
	return strings.HasPrefix(t, "audio/") || strings.HasPrefix(t, "image/") || strings.HasPrefix(t, "video/") || strings.HasSuffix(t, "+xml")
}
