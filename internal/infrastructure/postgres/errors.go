package postgres

import (
	"errors"
	"strings"
)

// redactParseError describes a parse failure without echoing the input. pgx quotes the
// whole connection string in its parse errors, password included, whatever shape it has.
func redactParseError(error) string {
	return "the connection string could not be parsed (expected postgres://user:password@host:port/dbname, with special characters in the user and password percent-encoded)"
}

// scrubURL removes the connection URL (and so its password) from an error's text.
func scrubURL(err error, databaseURL string) error {
	if err == nil || databaseURL == "" {
		return err
	}
	msg := strings.ReplaceAll(err.Error(), databaseURL, "<database url>")
	if msg == err.Error() {
		return err
	}
	return errors.New(msg)
}
