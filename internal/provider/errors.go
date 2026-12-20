package provider

import (
	"context"
	"errors"
	"net/url"
)

// SourceError is one list a backend could not return. The view for that list
// shows the error, so it doesn't look like there is nothing in it.
type SourceError struct {
	Source string // "kubernetes", "proxmox", "alertmanager"
	Part   string // "pods", "nodes", ...; "" means all of it
	Err    error
}

// Subject names what is missing: "kubernetes pods" or just "proxmox".
func (e *SourceError) Subject() string {
	if e.Part == "" {
		return e.Source
	}
	return e.Source + " " + e.Part
}

// Cause is the reason without the request URL. Go's HTTP errors start with the
// URL, which fills a table cell before it gets to "no route to host".
func (e *SourceError) Cause() string {
	err := e.Err
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out waiting for an answer"
	}
	return oneLine(err.Error())
}

func (e *SourceError) Error() string { return e.Subject() + ": " + e.Cause() }
func (e *SourceError) Unwrap() error { return e.Err }

// MissingPart returns the error that explains why a list from source is
// missing, or nil if that list was read.
func (s *Snapshot) MissingPart(source, part string) *SourceError {
	for _, err := range s.Errors {
		var se *SourceError
		if errors.As(err, &se) && se.Source == source && (se.Part == "" || se.Part == part) {
			return se
		}
	}
	return nil
}
