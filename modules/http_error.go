package modules

import (
	"errors"
	"net/url"
)

// withoutURL drops the request URL Go puts in every connection error, for services that
// only take their API key in the URL. What went wrong is kept.
func withoutURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}
