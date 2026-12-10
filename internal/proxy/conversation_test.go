package proxy

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
)

const statusInTransaction = 'T'

func TestConversationCommits(t *testing.T) {
	tests := []struct {
		name         string
		play         func(script *script)
		wantSteps    []string
		wantStrength effect
	}{
		{
			name: "single write",
			play: func(script *script) {
				script.query("insert into orders", statusIdle, "INSERT 0 1")
			},
			wantSteps:    []string{"insert into orders"},
			wantStrength: changesRows,
		},
		{
			name: "read",
			play: func(script *script) {
				script.query("select pay()", statusIdle, "SELECT 1")
			},
			wantSteps:    []string{"select pay()"},
			wantStrength: mayChangeRows,
		},
		{
			name: "write that matched nothing",
			play: func(script *script) {
				script.query("update orders", statusIdle, "UPDATE 0")
			},
			wantSteps:    []string{"update orders"},
			wantStrength: mayChangeRows,
		},
		{
			name: "transaction",
			play: func(script *script) {
				script.query("begin", statusInTransaction, "BEGIN")
				script.query("insert into orders", statusInTransaction, "INSERT 0 1")
				script.query("update stock", statusInTransaction, "UPDATE 2")
				script.query("commit", statusIdle, "COMMIT")
			},
			wantSteps:    []string{"insert into orders", "update stock"},
			wantStrength: changesRows,
		},
		{
			name: "rolled back transaction",
			play: func(script *script) {
				script.query("begin", statusInTransaction, "BEGIN")
				script.query("insert into orders", statusInTransaction, "INSERT 0 1")
				script.query("rollback", statusIdle, "ROLLBACK")
			},
		},
		{
			name: "transaction that kept going after a savepoint",
			play: func(script *script) {
				script.query("begin", statusInTransaction, "BEGIN")
				script.query("insert into orders", statusInTransaction, "INSERT 0 1")
				script.query("savepoint attempt", statusInTransaction, "SAVEPOINT")
				script.fail("insert into nowhere", 'E')
				script.query("rollback to attempt", statusInTransaction, "ROLLBACK")
				script.query("commit", statusIdle, "COMMIT")
			},
			wantSteps:    []string{"insert into orders"},
			wantStrength: changesRows,
		},
		{
			name: "failed write",
			play: func(script *script) {
				script.fail("insert into nowhere", statusIdle)
			},
		},
		{
			name: "session setting",
			play: func(script *script) {
				script.query("set timezone = 'UTC'", statusIdle, "SET")
			},
		},
		{
			name: "prepared statement used twice in one batch",
			play: func(script *script) {
				script.request(&pgproto3.Parse{Name: "add", Query: "insert into items"})
				script.request(&pgproto3.Bind{PreparedStatement: "add"})
				script.request(&pgproto3.Execute{})
				script.request(&pgproto3.Bind{PreparedStatement: "add"})
				script.request(&pgproto3.Execute{})
				script.request(&pgproto3.Sync{})
				script.reply(statusIdle, "INSERT 0 1", "INSERT 0 1")
			},
			wantSteps:    []string{"insert into items"},
			wantStrength: changesRows,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			played := &script{t: t, conversation: newConversation()}
			test.play(played)

			if !slices.Equal(played.committed.statements, test.wantSteps) {
				t.Errorf("committed %q, want %q", played.committed.statements, test.wantSteps)
			}

			if played.committed.strongest != test.wantStrength {
				t.Errorf("strength is %d, want %d", played.committed.strongest, test.wantStrength)
			}
		})
	}
}

func TestConversationOnlyHoldsFinishedExchanges(t *testing.T) {
	played := &script{t: t, conversation: newConversation()}
	played.request(&pgproto3.Parse{Query: "insert into orders"})
	played.request(&pgproto3.Bind{})
	played.request(&pgproto3.Execute{})

	if played.complete("INSERT 0 1") {
		t.Error("a reply the client is still waiting for was held back")
	}

	played.request(&pgproto3.Bind{})
	played.request(&pgproto3.Execute{})
	played.request(&pgproto3.Sync{})

	if !played.complete("INSERT 0 1") {
		t.Error("the last reply of a finished exchange was not held back")
	}
}

func TestConversationFindsCommitsItCanAskAbout(t *testing.T) {
	played := &script{t: t, conversation: newConversation()}
	played.query("begin", statusInTransaction, "BEGIN")
	played.query("select id from jobs for update skip locked", statusInTransaction, "SELECT 1")

	for statement, want := range map[string]bool{"COMMIT": true, " end work ; ": true, "commit and chain": false} {
		if got := played.conversation.isCommitAhead(encode(t, &pgproto3.Query{String: statement})); got != want {
			t.Errorf("%q is a commit to ask about: %v, want %v", statement, got, want)
		}
	}

	played.conversation.noteWriteCheck(false)
	played.query("commit", statusIdle, "COMMIT")

	if !played.committed.isChecked || played.committed.hasWritten {
		t.Errorf("the committed transaction is %+v", played.committed)
	}
}

func TestConversationDoesNotAskWhileStatementsAreUnderWay(t *testing.T) {
	played := &script{t: t, conversation: newConversation()}
	played.request(&pgproto3.Query{String: "insert into orders"})

	if played.conversation.isCommitAhead(encode(t, &pgproto3.Query{String: "commit"})) {
		t.Error("asked about a commit while an insert was still running")
	}
}

// script plays both sides of a connection and remembers the last transaction that was committed.
type script struct {
	t            *testing.T
	conversation *conversation
	committed    transaction
}

func (s *script) query(statement string, status byte, tags ...string) {
	s.request(&pgproto3.Query{String: statement})
	s.reply(status, tags...)
}

func (s *script) fail(statement string, status byte) {
	s.request(&pgproto3.Query{String: statement})
	s.conversation.observeError()
	s.reply(status)
}

func (s *script) request(message pgproto3.FrontendMessage) {
	s.t.Helper()

	if err := s.conversation.observeRequest(encode(s.t, message)); err != nil {
		s.t.Fatal(err)
	}
}

func (s *script) reply(status byte, tags ...string) {
	s.t.Helper()

	for _, tag := range tags {
		s.complete(tag)
	}

	if committed, hasCommitted := s.conversation.finishExchange(status); hasCommitted {
		s.committed = committed
	}
}

func (s *script) complete(tag string) bool {
	s.t.Helper()

	canHold, err := s.conversation.observeCompletion(encode(s.t, &pgproto3.CommandComplete{CommandTag: []byte(tag)}))
	if err != nil {
		s.t.Fatal(err)
	}

	return canHold
}

func encode(t *testing.T, message pgproto3.Message) frame {
	t.Helper()

	encodable, isEncodable := message.(interface {
		Encode(buffer []byte) ([]byte, error)
	})
	if !isEncodable {
		t.Fatalf("%T cannot be encoded", message)
	}

	encoded, err := encodable.Encode(nil)
	if err != nil {
		t.Fatal(err)
	}

	return encoded
}
