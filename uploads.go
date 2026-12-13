// Copyright (c) 2023 Spiral Scout. MIT license.
// Adapted from https://github.com/roadrunner-server/http/blob/v6.2.2/handler/uploads.go

package main

import (
	"errors"
	"io"
	"mime/multipart"
	"os"

	"go.uber.org/zap"
)

const (
	uploadErrNoFile    = 4
	uploadErrNoTmpDir  = 6
	uploadErrCantWrite = 7
)

type fileUpload struct {
	Name    string `json:"name"`
	Mime    string `json:"mime"`
	Size    int64  `json:"size"`
	Error   int    `json:"error"`
	TmpName string `json:"tmpName"`
}

func (b *requestBody) saveUploads(files map[string][]*multipart.FileHeader) error {
	b.uploads = make(formTree, len(files))
	for key, headers := range files {
		uploads := make([]*fileUpload, len(headers))
		for i, header := range headers {
			uploads[i] = b.saveUpload(header)
		}
		if err := b.uploads.add(key, uploads[0], uploads); err != nil {
			return err
		}
	}
	return nil
}

// PHP opens each upload by path, including parts that Go holds in memory.
func (b *requestBody) saveUpload(header *multipart.FileHeader) *fileUpload {
	file := &fileUpload{Name: header.Filename, Mime: header.Header.Get("Content-Type")}
	src, err := header.Open()
	if err != nil {
		file.Error = uploadErrNoFile
		return file
	}
	defer func() { _ = src.Close() }()

	tmp, err := os.CreateTemp("", "upload")
	if err != nil {
		file.Error = uploadErrNoTmpDir
		return file
	}
	file.TmpName = tmp.Name()
	b.tmpFiles = append(b.tmpFiles, file.TmpName)
	file.Size, err = io.Copy(tmp, src)
	if closeErr := tmp.Close(); err != nil || closeErr != nil {
		file.Error = uploadErrCantWrite
	}
	return file
}

func (b *requestBody) removeUploads(log *zap.Logger) {
	for _, name := range b.tmpFiles {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Error("failed to remove upload", zap.Error(err))
		}
	}
}
