package proxy

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgproto3"
)

const (
	messageBind            = 'B'
	messageCommandComplete = 'C'
	messageErrorResponse   = 'E'
	messageExecute         = 'E'
	messageFunctionCall    = 'F'
	messageParse           = 'P'
	messageQuery           = 'Q'
	messageReadyForQuery   = 'Z'
	messageSync            = 'S'

	statusIdle = 'I'
)

var commitPattern = regexp.MustCompile(`(?i)^\s*(?:commit|end)(?:\s+(?:work|transaction))?\s*;?\s*$`)

type effect int

const (
	changesNothing effect = iota
	mayChangeRows
	changesRows
)

// exchange is everything between two ReadyForQuery messages: the unit in which PostgreSQL commits.
type exchange struct {
	statements []string
	completed  int
	isSealed   bool
}

// transaction is the work PostgreSQL has accepted but may still throw away.
type transaction struct {
	statements   []string
	strongest    effect
	wasDiscarded bool
	// isChecked is set when PostgreSQL was asked, just before the COMMIT, whether the transaction had written anything,
	// and hasWritten holds its answer. It settles what a command tag leaves open.
	isChecked  bool
	hasWritten bool
}

// add keeps the statements that best explain the transaction: the writes, or while there are none, possible writes.
func (t *transaction) add(statement string, strength effect) {
	if strength == changesNothing || strength < t.strongest {
		return
	}

	if strength > t.strongest {
		t.statements = nil
		t.strongest = strength
	}

	if count := len(t.statements); count == 0 || t.statements[count-1] != statement {
		t.statements = append(t.statements, statement)
	}
}

// conversation follows one connection closely enough to know which statements make up each transaction.
type conversation struct {
	mu        sync.Mutex
	prepared  map[string]string
	portals   map[string]string
	exchanges []*exchange
	current   transaction
}

func newConversation() *conversation {
	return &conversation{prepared: map[string]string{}, portals: map[string]string{}}
}

// isCommitAhead reports whether a message is a COMMIT sent while nothing else is under way, so that the server is
// waiting inside the transaction and can be asked what it has written.
func (c *conversation) isCommitAhead(message frame) bool {
	if message.kind() != messageQuery {
		return false
	}

	var query pgproto3.Query
	if err := query.Decode(message.body()); err != nil {
		return false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.exchanges) == 0 && commitPattern.MatchString(query.String)
}

// noteWriteCheck keeps PostgreSQL's answer to whether the transaction about to commit has written anything.
func (c *conversation) noteWriteCheck(hasWritten bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.current.isChecked = true
	c.current.hasWritten = hasWritten
}

func (c *conversation) observeRequest(message frame) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	switch message.kind() {
	case messageQuery:
		var query pgproto3.Query
		if err := query.Decode(message.body()); err != nil {
			return fmt.Errorf("decode query: %w", err)
		}

		c.exchanges = append(c.exchanges, &exchange{statements: []string{query.String}, isSealed: true})
	case messageFunctionCall:
		c.exchanges = append(c.exchanges, &exchange{statements: []string{"function call"}, isSealed: true})
	case messageParse:
		var parse pgproto3.Parse
		if err := parse.Decode(message.body()); err != nil {
			return fmt.Errorf("decode parse: %w", err)
		}

		c.prepared[parse.Name] = parse.Query
	case messageBind:
		var bind pgproto3.Bind
		if err := bind.Decode(message.body()); err != nil {
			return fmt.Errorf("decode bind: %w", err)
		}

		c.portals[bind.DestinationPortal] = c.prepared[bind.PreparedStatement]
	case messageExecute:
		var execute pgproto3.Execute
		if err := execute.Decode(message.body()); err != nil {
			return fmt.Errorf("decode execute: %w", err)
		}

		unsealed := c.unsealedExchange()
		unsealed.statements = append(unsealed.statements, c.portals[execute.Portal])
	case messageSync:
		c.unsealedExchange().isSealed = true
	}

	return nil
}

// observeCompletion reports whether the reply can safely be held back until the exchange ends. A client that has not
// asked for the end of the exchange yet may be waiting for this very reply.
func (c *conversation) observeCompletion(message frame) (canHold bool, err error) {
	var complete pgproto3.CommandComplete
	if err := complete.Decode(message.body()); err != nil {
		return false, fmt.Errorf("decode command complete: %w", err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.exchanges) == 0 {
		return false, nil
	}

	ongoing := c.exchanges[0]
	statement := ongoing.statements[min(ongoing.completed, len(ongoing.statements)-1)]
	ongoing.completed++

	tag := string(complete.CommandTag)

	switch tag {
	case "ROLLBACK":
		c.current.wasDiscarded = true
	case "COMMIT":
		c.current.wasDiscarded = false
	}

	c.current.add(statement, classifyTag(tag))

	return ongoing.isSealed, nil
}

func (c *conversation) observeError() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.current.wasDiscarded = true
}

// finishExchange returns the transaction that has just been committed, if there is one.
func (c *conversation) finishExchange(status byte) (committed transaction, hasCommitted bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.exchanges) > 0 {
		c.exchanges = c.exchanges[1:]
	}

	if status != statusIdle {
		return transaction{}, false
	}

	ended := c.current
	c.current = transaction{}

	return ended, !ended.wasDiscarded && ended.strongest != changesNothing
}

func (c *conversation) unsealedExchange() *exchange {
	if count := len(c.exchanges); count > 0 && !c.exchanges[count-1].isSealed {
		return c.exchanges[count-1]
	}

	opened := &exchange{}
	c.exchanges = append(c.exchanges, opened)

	return opened
}

func classifyTag(tag string) effect {
	verb, _, _ := strings.Cut(tag, " ")

	switch verb {
	case "INSERT", "UPDATE", "DELETE", "MERGE":
		return classifyRowCount(tag)
	case "SELECT", "COPY", "CALL", "DO", "FETCH":
		return mayChangeRows
	case "BEGIN", "START", "COMMIT", "ROLLBACK", "SAVEPOINT", "RELEASE", "SET", "RESET", "SHOW", "DISCARD",
		"PREPARE", "DEALLOCATE", "DECLARE", "CLOSE", "MOVE", "LISTEN", "UNLISTEN", "NOTIFY", "LOCK", "EXPLAIN":
		return changesNothing
	default:
		return changesRows
	}
}

// classifyRowCount treats a write that touched no rows as a maybe, because a trigger can still have written elsewhere.
func classifyRowCount(tag string) effect {
	count, err := strconv.Atoi(tag[strings.LastIndexByte(tag, ' ')+1:])
	if err == nil && count == 0 {
		return mayChangeRows
	}

	return changesRows
}
