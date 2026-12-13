// Copyright (c) 2023 Spiral Scout. MIT license.
// Adapted from https://github.com/roadrunner-server/http/blob/v6.2.2/handler/parse.go

package main

import (
	"bytes"
	"encoding/base64"
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"errors"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"github.com/aws/aws-lambda-go/events"
	httpV1proto "github.com/roadrunner-server/api/v4/build/http/v1"
)

type requestBody struct {
	raw      []byte
	fields   formTree
	uploads  formTree
	tmpFiles []string
}

func (b *requestBody) parse(event *events.APIGatewayV2HTTPRequest) error {
	if event.IsBase64Encoded {
		decoded, err := base64.StdEncoding.DecodeString(event.Body)
		if err != nil {
			return err
		}
		b.raw = decoded
	} else {
		b.raw = []byte(event.Body)
	}

	switch event.RequestContext.HTTP.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
	default:
		return nil
	}
	for name, value := range event.Headers {
		if strings.EqualFold(name, "Content-Type") {
			return b.parseForm(value)
		}
	}
	return nil
}

func (b *requestBody) parseForm(contentType string) error {
	mediaType, _, _ := strings.Cut(contentType, ";")
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "application/x-www-form-urlencoded":
		values, err := url.ParseQuery(string(b.raw))
		if err != nil {
			return err
		}
		return b.setFields(values)
	case "multipart/form-data":
		_, params, err := mime.ParseMediaType(contentType)
		if err != nil {
			return err
		}
		reader := multipart.NewReader(bytes.NewReader(b.raw), params["boundary"])
		form, err := reader.ReadForm(32 << 20)
		if err != nil {
			return err
		}
		defer func() { _ = form.RemoveAll() }()

		if err := b.setFields(form.Value); err != nil {
			return err
		}
		return b.saveUploads(form.File)
	default:
		return nil
	}
}

func (b *requestBody) setFields(values url.Values) error {
	b.fields = make(formTree, len(values))
	for key, v := range values {
		if err := b.fields.add(key, v[len(v)-1], v); err != nil {
			return err
		}
	}
	return nil
}

func (b *requestBody) encode(req *httpV1proto.Request) ([]byte, error) {
	req.Parsed = b.fields != nil
	if !req.Parsed {
		return b.raw, nil
	}

	// Match the HTTP plugin's JSON encoding for field values and filenames.
	if b.uploads != nil {
		data, err := json.Marshal(b.uploads, jsonv1.DefaultOptionsV1())
		if err != nil {
			return nil, err
		}
		req.Uploads = data
	}
	if len(b.fields) == 0 {
		return nil, nil
	}
	return json.Marshal(b.fields, jsonv1.DefaultOptionsV1())
}

type formTree map[string]any

// A trailing [] keeps every value. Scalar fields use the last value and files use the first.
func (tree formTree) add[V string | *fileUpload](name string, scalar V, list []V) error {
	keys := fieldKeys(name)
	if len(keys) == 0 {
		return nil
	}
	var value any = scalar
	if len(keys) > 1 && keys[len(keys)-1] == "" {
		keys = keys[:len(keys)-1]
		value = list
	}

	for _, key := range keys[:len(keys)-1] {
		current := tree[key]
		if child, ok := current.(formTree); ok {
			tree = child
			continue
		}
		if !emptyField(current) {
			return errors.New("conflicting form fields")
		}
		child := make(formTree)
		tree[key] = child
		tree = child
	}

	key := keys[len(keys)-1]
	// An empty parent field can accompany a populated branch, e.g. a=&a[b]=1.
	if tree[key] != nil && emptyField(value) {
		return nil
	}
	if _, branch := tree[key].(formTree); branch {
		return errors.New("conflicting form fields")
	}
	tree[key] = value
	return nil
}

func emptyField(value any) bool {
	switch v := value.(type) {
	case string:
		return v == ""
	case []string:
		return len(v) == 1 && v[0] == ""
	default:
		return value == nil
	}
}

// fieldKeys splits PHP bracket notation and skips names beyond RoadRunner's depth limit.
func fieldKeys(name string) []string {
	const maxDepth = 127
	keys := make([]string, 0, 4)
	var part strings.Builder
	for _, c := range name {
		switch c {
		case ' ':
			continue
		case '[':
			if part.Len() > 0 || len(keys) == 0 {
				keys = append(keys, part.String())
				part.Reset()
			}
		case ']':
			keys = append(keys, part.String())
			part.Reset()
		default:
			part.WriteRune(c)
		}
		if len(keys) > maxDepth {
			return nil
		}
	}
	if part.Len() > 0 || len(keys) == 0 {
		keys = append(keys, part.String())
	}
	if len(keys) > maxDepth {
		return nil
	}
	return keys
}
