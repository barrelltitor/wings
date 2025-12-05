package router

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/apex/log"
	"github.com/gin-gonic/gin"

	"github.com/pterodactyl/wings/router/downloader"
	"github.com/pterodactyl/wings/router/middleware"
	"github.com/pterodactyl/wings/server/filesystem"
)

func abortIfUnknownArchive(c *gin.Context, err error) bool {
	if filesystem.IsErrorCode(err, filesystem.ErrCodeUnknownArchive) {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"error": "The archive provided is in a format Wings does not understand.",
		})
		return true
	}
	return false
}

// downloads a plugin archive or file into the server's data directory
// and optionally decompresses it once completed
// if no install path is provided, it will install in the directory's root

func postServerInstallPlugin(c *gin.Context) {
	s := middleware.ExtractServer(c)
	lg := middleware.ExtractLogger(c).WithField("server", s.ID())
	ctx := c.Request.Context()

	var data struct {
		DownloadURL string `json:"download_url"`
		InstallPath string `json:"install_path"`
		Decompress  bool   `json:"decompress"`
	}
	if err := c.BindJSON(&data); err != nil {
		return
	}
	if data.DownloadURL == "" {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"error": "download_url is required.",
		})
		return
	}

	u, err := url.Parse(data.DownloadURL)
	if err != nil {
		if e, ok := err.(*url.Error); ok {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"error": "An error occurred while parsing that URL: " + e.Err.Error(),
			})
			return
		}
		middleware.CaptureAndAbort(c, err)
		return
	}

	if err := s.Filesystem().HasSpaceErr(true); err != nil {
		middleware.CaptureAndAbort(c, err)
		return
	}

	lg.WithFields(log.Fields{
		"url":         u.String(),
		"installPath": data.InstallPath,
		"decompress":  data.Decompress,
	}).Info("starting plugin install")

	cleanPath := strings.TrimLeft(filepath.Clean(data.InstallPath), "/")
	if cleanPath != "" {
		if err := s.Filesystem().UnixFS().MkdirAll(cleanPath, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			middleware.CaptureAndAbort(c, err)
			return
		}
	}

	dl := downloader.New(s, downloader.DownloadRequest{
		Directory: data.InstallPath,
		URL:       u,
		UseHeader: false,
	})

	if err := dl.Execute(); err != nil {
		middleware.CaptureAndAbort(c, err)
		return
	}

	downloadedPath := dl.Path()
	fileName := filepath.Base(downloadedPath)

	st, err := s.Filesystem().Stat(downloadedPath)
	if err != nil {
		middleware.CaptureAndAbort(c, err)
		return
	}

	if data.Decompress {
		lg.WithField("archive", fileName).Debug("checking if space is available for plugin decompression")
		if err := s.Filesystem().SpaceAvailableForDecompression(ctx, data.InstallPath, fileName); err != nil {
			if abortIfUnknownArchive(c, err) {
				return
			}
			middleware.CaptureAndAbort(c, err)
			return
		}

		lg.WithField("archive", fileName).Info("decompressing downloaded plugin archive")
		if err := s.Filesystem().DecompressFile(ctx, data.InstallPath, fileName); err != nil {
			if strings.Contains(err.Error(), "text file busy") {
				c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
					"error": "One or more files this archive is attempting to overwrite are currently in use by another process. Please try again.",
				})
				return
			}
			if abortIfUnknownArchive(c, err) {
				return
			}
			middleware.CaptureAndAbort(c, err)
			return
		}

		if err := s.Filesystem().Delete(downloadedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			middleware.CaptureAndAbort(c, err)
			return
		}
	}

	lg.WithField("path", downloadedPath).Info("completed plugin install")

	c.JSON(http.StatusOK, gin.H{
		"path":         downloadedPath,
		"file":         st,
		"decompressed": data.Decompress,
	})
}

// deletes plugin files
// deletes all server files if DeleteAll is tru
// otherwise, specific files or directories are deleted
func postServerUninstallPlugin(c *gin.Context) {
	s := middleware.ExtractServer(c)
	lg := middleware.ExtractLogger(c).WithField("server", s.ID())

	var data struct {
		DeleteAll bool     `json:"delete_all"`
		Paths     []string `json:"paths"`
	}
	if err := c.BindJSON(&data); err != nil {
		return
	}

	if data.DeleteAll {
		lg.Info("uninstalling plugin: deleting all server files")
		if err := s.Filesystem().TruncateRootDirectory(); err != nil {
			middleware.CaptureAndAbort(c, err)
			return
		}
		c.Status(http.StatusNoContent)
		return
	}

	if len(data.Paths) == 0 {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"error": "No paths were provided for deletion.",
		})
		return
	}

	lg.WithField("paths", data.Paths).Info("uninstalling plugin: deleting specified paths")
	for _, p := range data.Paths {
		cleaned := strings.TrimSpace(p)
		if cleaned == "" || cleaned == "/" {
			continue
		}
		if err := s.Filesystem().Delete(p); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			middleware.CaptureAndAbort(c, err)
			return
		}
	}

	c.Status(http.StatusNoContent)
}
