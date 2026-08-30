package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type document struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	SourceURL    string    `json:"source_url,omitempty"`
	SourceFormat string    `json:"source_format"`
	Source       string    `json:"source"`
	Gemtext      string    `json:"gemtext"`
	Public       bool      `json:"public"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func (a *app) saveDocument(doc *document) error {
	a.storeMu.Lock()
	defer a.storeMu.Unlock()

	if doc.ID == "" {
		id, err := randomID()
		if err != nil {
			return err
		}
		doc.ID = id
	}
	if !validID(doc.ID) {
		return errors.New("invalid document ID")
	}

	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(a.docsDir, ".document-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempName, filepath.Join(a.docsDir, doc.ID+".json"))
}

func (a *app) loadDocument(id string) (document, error) {
	a.storeMu.RLock()
	defer a.storeMu.RUnlock()
	return a.loadDocumentUnlocked(id)
}

func (a *app) loadDocumentUnlocked(id string) (document, error) {
	var doc document
	if !validID(id) {
		return doc, os.ErrNotExist
	}
	data, err := os.ReadFile(filepath.Join(a.docsDir, id+".json"))
	if err != nil {
		return doc, err
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return doc, err
	}
	return doc, nil
}

func (a *app) listDocuments() ([]document, error) {
	a.storeMu.RLock()
	defer a.storeMu.RUnlock()
	entries, err := os.ReadDir(a.docsDir)
	if err != nil {
		return nil, err
	}
	docs := make([]document, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		doc, err := a.loadDocumentUnlocked(id)
		if err != nil {
			continue
		}
		docs = append(docs, doc)
	}
	sort.Slice(docs, func(i, j int) bool {
		return docs[i].UpdatedAt.After(docs[j].UpdatedAt)
	})
	return docs, nil
}

func (a *app) deleteDocument(id string) error {
	if !validID(id) {
		return os.ErrNotExist
	}
	a.storeMu.Lock()
	defer a.storeMu.Unlock()
	return os.Remove(filepath.Join(a.docsDir, id+".json"))
}

func randomID() (string, error) {
	value := make([]byte, 12)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func validID(id string) bool {
	if len(id) != 24 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}
