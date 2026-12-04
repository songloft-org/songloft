package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"songloft/internal/models"
)

// decodePlaylistBackup decodes one song at a time so the JSON decoder does not
// buffer the entire backup in addition to the decoded records.
func decodePlaylistBackup(r io.Reader) (*models.BackupData, error) {
	decoder := json.NewDecoder(r)
	decoder.UseNumber()
	var data models.BackupData
	err := readBackupObject(decoder, func(field string) error {
		switch field {
		case "version":
			return decoder.Decode(&data.Version)
		case "exported_at":
			return decoder.Decode(&data.ExportedAt)
		case "tags":
			return readBackupArray[models.BackupTag](decoder, &data.Tags, nil)
		case "playlists":
			return readBackupArray(decoder, &data.Playlists, func(playlist *models.BackupPlaylist) error {
				return readBackupPlaylist(decoder, playlist)
			})
		default:
			return skipBackupValue(decoder)
		}
	})
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("备份 JSON 包含多余数据")
	}
	if data.Version != 1 && data.Version != models.BackupVersion {
		return nil, fmt.Errorf("不支持的备份版本: %d", data.Version)
	}
	return &data, nil
}

func readBackupPlaylist(decoder *json.Decoder, p *models.BackupPlaylist) error {
	return readBackupObject(decoder, func(field string) error {
		switch field {
		case "name":
			return decoder.Decode(&p.Name)
		case "type":
			return decoder.Decode(&p.Type)
		case "description":
			return decoder.Decode(&p.Description)
		case "labels":
			return decoder.Decode(&p.Labels)
		case "tag_ids":
			return decoder.Decode(&p.TagIDs)
		case "songs":
			return readBackupArray[models.BackupSong](decoder, &p.Songs, nil)
		default:
			return skipBackupValue(decoder)
		}
	})
}

func readBackupObject(decoder *json.Decoder, readField func(string) error) error {
	start, err := decoder.Token()
	if err != nil {
		return err
	}
	if start != json.Delim('{') {
		return errors.New("备份格式需要 JSON 对象")
	}
	for decoder.More() {
		field, err := decoder.Token()
		if err != nil {
			return err
		}
		name, ok := field.(string)
		if !ok {
			return errors.New("备份格式包含无效字段名")
		}
		if err := readField(strings.ToLower(name)); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

func readBackupArray[T any](decoder *json.Decoder, values *[]T, decode func(*T) error) error {
	start, err := decoder.Token()
	if err != nil {
		return err
	}
	if start == nil {
		*values = nil
		return nil
	}
	if start != json.Delim('[') {
		return errors.New("备份格式需要 JSON 数组")
	}
	if decode == nil {
		decode = func(value *T) error { return decoder.Decode(value) }
	}
	items := []T{}
	for decoder.More() {
		var item T
		if err := decode(&item); err != nil {
			return err
		}
		items = append(items, item)
	}
	if _, err := decoder.Token(); err != nil {
		return err
	}
	*values = items
	return nil
}

// Skip extensions without buffering their whole contents. Match encoding/json's
// maximum nesting level because Token handles delimiters incrementally.
func skipBackupValue(decoder *json.Decoder) error {
	const maxDepth = 10000
	depth := 0
	for {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		switch token {
		case json.Delim('{'), json.Delim('['):
			depth++
			if depth > maxDepth {
				return errors.New("备份 JSON 嵌套层级过多")
			}
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
		}
	}
}
