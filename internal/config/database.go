package config

import (
	"net"
	"net/url"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// DSN selects the same single schema for migrations and application queries.
func (c DatabaseConfig) DSN() string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(c.User, c.Password),
		Host:     net.JoinHostPort(c.Host, strconv.Itoa(c.Port)),
		Path:     "/" + c.Database,
		RawQuery: "search_path=" + url.QueryEscape(pgx.Identifier{c.Schema}.Sanitize()),
	}
	return u.String()
}
