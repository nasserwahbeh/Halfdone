// Package database makes disposable copies of a PostgreSQL database and reads back everything in them.
package database

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	maintenanceDatabase    = "postgres"
	copyNamePrefix         = "halfdone"
	disconnectPollInterval = 20 * time.Millisecond

	countCommitsQuery = `select pg_snapshot_xmax(pg_current_snapshot())::text::bigint`

	countClientsQuery = `
		select count(*) from pg_stat_activity
		where datname = $1 and backend_type = 'client backend'`

	checkWritesQuery = `
		select backend_xid is not null, state is not null
		from pg_stat_activity
		where pid = $1`

	countBackendsQuery = `
		select count(*) from pg_stat_activity
		where datname = $1 and backend_type = 'client backend' and pid = any ($2::bigint[])`
)

// Server clones one source database and never writes to the original.
type Server struct {
	sourceURL *url.URL
	config    *pgx.ConnConfig
	template  string
	workspace string

	mu          sync.Mutex
	maintenance *pgx.Conn
}

// Connect opens a maintenance connection to the server that holds the database at rawURL.
func Connect(ctx context.Context, rawURL string) (*Server, error) {
	sourceURL, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.New("the database URL is not valid")
	}

	config, err := pgx.ParseConfig(rawURL)
	if err != nil {
		return nil, fmt.Errorf("read database URL: %w", err)
	}

	maintenanceConfig := config.Copy()
	maintenanceConfig.Database = maintenanceDatabase

	maintenance, err := pgx.ConnectConfig(ctx, maintenanceConfig)
	if err != nil {
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}

	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return nil, fmt.Errorf("name database copies: %w", err)
	}

	copyName := copyNamePrefix + "_" + hex.EncodeToString(suffix)

	return &Server{
		sourceURL:   sourceURL,
		config:      config,
		template:    copyName + "_template",
		workspace:   copyName + "_workspace",
		maintenance: maintenance,
	}, nil
}

// Address is where the PostgreSQL server listens.
func (s *Server) Address() string {
	return net.JoinHostPort(s.config.Host, strconv.Itoa(int(s.config.Port)))
}

// SourceName is the name of the database being copied.
func (s *Server) SourceName() string {
	return s.config.Database
}

// WorkspaceName is the name of the copy that the app works on.
func (s *Server) WorkspaceName() string {
	return s.workspace
}

// ProxiedURL is the source URL with its address replaced, for handing to the app.
func (s *Server) ProxiedURL(address string) string {
	proxied := *s.sourceURL
	proxied.Host = address

	query := proxied.Query()
	query.Set("sslmode", "disable")
	proxied.RawQuery = query.Encode()

	return proxied.String()
}

// TakeTemplate copies the source database once, so that later changes to it cannot affect a run.
func (s *Server) TakeTemplate(ctx context.Context) error {
	if err := s.createCopy(ctx, s.template, s.config.Database); err != nil {
		return fmt.Errorf("copy database %q (is something else connected to it?): %w", s.config.Database, err)
	}

	return nil
}

// ResetWorkspace replaces the workspace with a fresh copy of the template.
func (s *Server) ResetWorkspace(ctx context.Context) error {
	if err := s.dropCopy(ctx, s.workspace); err != nil {
		return err
	}

	if err := s.createCopy(ctx, s.workspace, s.template); err != nil {
		return fmt.Errorf("reset workspace: %w", err)
	}

	return nil
}

// CountCommits returns a number that grows whenever the server finishes a transaction that wrote something.
func (s *Server) CountCommits(ctx context.Context) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var commits uint64
	if err := s.maintenance.QueryRow(ctx, countCommitsQuery).Scan(&commits); err != nil {
		return 0, fmt.Errorf("read transaction counter: %w", err)
	}

	return commits, nil
}

// WaitDisconnected blocks until PostgreSQL has rolled back and forgotten every connection to the workspace.
func (s *Server) WaitDisconnected(ctx context.Context) error {
	ticker := time.NewTicker(disconnectPollInterval)
	defer ticker.Stop()

	for {
		count, err := s.countClients(ctx)
		if err != nil {
			return err
		}

		if count == 0 {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %d connections to close: %w", count, ctx.Err())
		case <-ticker.C:
		}
	}
}

// WaitGone blocks until PostgreSQL has rolled back and forgotten the given connections, which is what killing one
// process out of several leaves to wait for.
func (s *Server) WaitGone(ctx context.Context, backends []uint32) error {
	ticker := time.NewTicker(disconnectPollInterval)
	defer ticker.Stop()

	processIDs := make([]int64, len(backends))
	for i, backend := range backends {
		processIDs[i] = int64(backend)
	}

	for {
		var count int

		s.mu.Lock()
		err := s.maintenance.QueryRow(ctx, countBackendsQuery, s.workspace, processIDs).Scan(&count)
		s.mu.Unlock()

		if err != nil {
			return fmt.Errorf("count connections: %w", err)
		}

		if count == 0 {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %d connections to close: %w", count, ctx.Err())
		case <-ticker.C:
		}
	}
}

// CheckWrites reports whether the open transaction of a server process has been given a transaction id, which
// PostgreSQL only does once it writes. isKnown is false when the process is gone or hidden from this connection.
func (s *Server) CheckWrites(ctx context.Context, backend uint32) (hasWritten, isKnown bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.maintenance.QueryRow(ctx, checkWritesQuery, int64(backend)).Scan(&hasWritten, &isKnown); err != nil {
		return false, false
	}

	return hasWritten, isKnown
}

// WaitDone runs a query on the workspace until it returns true, over one connection, since a fresh connection for
// every check would soon use up the ports of a busy machine. onCheck is called before each check and can end the wait
// early by returning true.
func (s *Server) WaitDone(ctx context.Context, query string, interval time.Duration, onCheck func() bool) error {
	connection, err := s.connectWorkspace(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = connection.Close(context.WithoutCancel(ctx)) }()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		if onCheck() {
			return nil
		}

		var isDone bool
		if err := connection.QueryRow(ctx, query).Scan(&isDone); err != nil {
			return fmt.Errorf("ask whether the action is done: %w", err)
		}

		if isDone {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// Close drops both copies and disconnects.
func (s *Server) Close(ctx context.Context) error {
	err := errors.Join(s.dropCopy(ctx, s.workspace), s.dropCopy(ctx, s.template))

	s.mu.Lock()
	defer s.mu.Unlock()

	return errors.Join(err, s.maintenance.Close(ctx))
}

func (s *Server) countClients(ctx context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var count int
	if err := s.maintenance.QueryRow(ctx, countClientsQuery, s.workspace).Scan(&count); err != nil {
		return 0, fmt.Errorf("count connections: %w", err)
	}

	return count, nil
}

func (s *Server) createCopy(ctx context.Context, name, original string) error {
	return s.execute(ctx, fmt.Sprintf("create database %s template %s", quote(name), quote(original)))
}

func (s *Server) dropCopy(ctx context.Context, name string) error {
	if err := s.execute(ctx, fmt.Sprintf("drop database if exists %s with (force)", quote(name))); err != nil {
		return fmt.Errorf("drop copy: %w", err)
	}

	return nil
}

func (s *Server) execute(ctx context.Context, statement string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.maintenance.Exec(ctx, statement)

	return err
}

func (s *Server) connectWorkspace(ctx context.Context) (*pgx.Conn, error) {
	config := s.config.Copy()
	config.Database = s.workspace

	connection, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect to workspace: %w", err)
	}

	return connection, nil
}

func quote(name string) string {
	return pgx.Identifier{name}.Sanitize()
}
