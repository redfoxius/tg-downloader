package telegram

import (
	"testing"

	"github.com/gotd/td/tg"
)

func TestParentComment(t *testing.T) {
	cases := []struct{ msg, top, want int }{
		{500, 0, 0},     // reply to the thread root, no top set
		{500, 500, 0},   // reply to the thread root
		{510, 500, 510}, // reply to another comment
	}
	for _, c := range cases {
		if got := parentComment(c.msg, c.top); got != c.want {
			t.Errorf("parentComment(%d,%d) = %d, want %d", c.msg, c.top, got, c.want)
		}
	}
}

func TestProtectedChats(t *testing.T) {
	got := protectedChats([]tg.ChatClass{
		&tg.Channel{ID: 1, Megagroup: true, Noforwards: true},
		&tg.Channel{ID: 2, Megagroup: true},
		&tg.Chat{ID: 3, Noforwards: true},
		&tg.ChatForbidden{ID: 4},
	})
	if !got[1] || got[2] || !got[3] || got[4] {
		t.Errorf("protectedChats = %v", got)
	}
}

func TestCommentFromProtectedMessage(t *testing.T) {
	c := commentFrom(&tg.Message{ID: 5, Message: "x", Noforwards: true}, nil)
	if !c.Protected {
		t.Error("message noforwards flag must mark the comment protected")
	}
}

func TestPostFromProtectedMessage(t *testing.T) {
	p, ok := postFrom(&tg.Message{ID: 5, Message: "x", Noforwards: true})
	if !ok || !p.Protected {
		t.Errorf("post = %+v, ok = %v", p, ok)
	}
}
