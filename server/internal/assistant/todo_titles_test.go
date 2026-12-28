//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The assistant's own title stays when it is a real one; one that is the prompt, too long or a prompt's opening is
// cleaned and named again by the model.
func TestTaskTitle(t *testing.T) {
	s := newTestService(t, newFakeHub())
	ctx := context.Background()
	long := "ultrathink 主人 11-05 19:47 的反馈，已授权直接开工：修登录崩溃，顺便把日志也整理一下再发版"
	for _, c := range []struct {
		given, prompt, want string
		retitle             bool
	}{
		{"修登录崩溃", long, "修登录崩溃", false},
		{"", long, "修登录崩溃，顺便把日志也整理一下再发版", true},
		{"ultrathink 修登录崩溃", long, "修登录崩溃", true},
		{long, long, "修登录崩溃，顺便把日志也整理一下再发版", true},
	} {
		got, retitle := s.taskTitle(ctx, c.given, c.prompt)
		if got != c.want || retitle != c.retitle {
			t.Errorf("taskTitle(%q) = %q %v, want %q %v", c.given, got, retitle, c.want, c.retitle)
		}
		if n := utf8.RuneCountInString(got); n > 20 {
			t.Errorf("%q has %d characters", got, n)
		}
	}
}

// The model's title replaces the cleaned one in the background; a title the user gave first stays; without a model
// the cleaned one stays.
func TestTodoTitledByTheModel(t *testing.T) {
	e := newTodoEnv(t, nil)
	ctx := context.Background()
	prompt := "ultrathink 主人 11-05 19:47 的反馈，已授权直接开工：agent_start 建的待办标题太难看了，改成短标题"

	e.f.mu.Lock()
	e.f.todoTitleReply = "「待办改用短标题」\n"
	e.f.mu.Unlock()
	title, _ := e.s.taskTitle(ctx, "", prompt)
	todo, err := e.s.createTodo(ctx, title, prompt, "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	e.s.nameTodoLater(ctx, todo.ID, title, prompt)
	e.s.todos.titling.Wait()
	if got := e.get(todo.ID).Title; got != "待办改用短标题" {
		t.Fatalf("title = %q", got)
	}
	e.f.mu.Lock()
	asked := e.f.todoTitleAsked
	e.f.mu.Unlock()
	if len(asked) != 1 || !strings.Contains(asked[0].User, "agent_start 建的待办标题") {
		t.Fatalf("asked %+v", asked)
	}

	// Renamed by the user before the model answers: the user's stays.
	todo2, _ := e.s.createTodo(ctx, title, prompt, "conv1", "")
	e.must("PATCH", "/api/v1/todos/"+todo2.ID, `{"title":"我自己起的"}`)
	e.s.nameTodoLater(ctx, todo2.ID, title, prompt)
	e.s.todos.titling.Wait()
	if got := e.get(todo2.ID).Title; got != "我自己起的" {
		t.Fatalf("the user's title was replaced: %q", got)
	}

	// No model: the cleaned title stays.
	e.f.mu.Lock()
	e.f.todoTitleErr = errors.New("no model")
	e.f.mu.Unlock()
	todo3, _ := e.s.createTodo(ctx, title, prompt, "conv1", "")
	e.s.nameTodoLater(ctx, todo3.ID, title, prompt)
	e.s.todos.titling.Wait()
	if got := e.get(todo3.ID).Title; got != title {
		t.Fatalf("title = %q, want %q", got, title)
	}
}

// task_plan's todo: a prompt-like title from the assistant is cleaned at once and named by the model.
func TestPlanTaskTodoTitle(t *testing.T) {
	s := newTestService(t, newFakeHub())
	ctx := context.Background()
	got, retitle := s.taskTitle(ctx, "秘书派活（主人授权过）：把周报发到群里", "秘书派活（主人授权过）：把周报发到群里，先给我看一眼")
	if got != "把周报发到群里" || !retitle {
		t.Fatalf("%q %v", got, retitle)
	}
}

func TestTodosRetitle(t *testing.T) {
	e := newTodoEnv(t, nil)
	ctx := context.Background()
	prompt := "ultrathink ultracode 主人 11-05 19:47 的反馈，已授权直接开工：收件箱的已读同步到飞书"
	old := clip(oneLine(prompt), 40)
	fromPrompt, _ := e.s.createTodo(ctx, old, prompt, "conv1", "")
	good, _ := e.s.createTodo(ctx, "已读同步到飞书", prompt, "conv1", "")
	byHand, _ := e.s.createTodo(ctx, old, prompt, "", "")
	renamed, _ := e.s.createTodo(ctx, "这是我改过的一个特别特别特别长的待办标题哦", prompt, "conv1", "")
	// Typed by the user, only looking like a prompt: a bracket, a date, or the prompt's opening but short.
	looks, _ := e.s.createTodo(ctx, "【紧急】修登录", prompt, "conv1", "")
	dated, _ := e.s.createTodo(ctx, "11/05 反馈：修登录", prompt, "conv1", "")
	short, _ := e.s.createTodo(ctx, "ultrathink ultracode", prompt, "conv1", "")
	e.f.mu.Lock()
	e.f.todoTitleReply = "收件箱已读同步飞书"
	e.f.mu.Unlock()
	run := func(dry bool) assistantwire.WorkspaceRetitleResult {
		res, err := e.s.retitleTodos(ctx, dry)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := run(true)
	want := assistantwire.WorkspaceRetitledTask{ID: assistantwire.TaskID(fromPrompt.ID), OldTitle: assistantwire.TaskTitle(old), NewTitle: "收件箱已读同步飞书"}
	if !res.DryRun || len(res.Todos) != 1 || res.Todos[0] != want {
		t.Fatalf("dry run = %+v", res)
	}
	if got := e.get(fromPrompt.ID).Title; got != old {
		t.Fatalf("a dry run renamed it: %q", got)
	}
	res = run(false)
	if res.DryRun || len(res.Todos) != 1 || e.get(fromPrompt.ID).Title != "收件箱已读同步飞书" {
		t.Fatalf("retitle = %+v, title %q", res, e.get(fromPrompt.ID).Title)
	}
	for _, id := range []string{good.ID, byHand.ID, renamed.ID, looks.ID, dated.ID, short.ID} {
		if before, after := map[string]string{good.ID: "已读同步到飞书", byHand.ID: old, renamed.ID: "这是我改过的一个特别特别特别长的待办标题哦",
			looks.ID: "【紧急】修登录", dated.ID: "11/05 反馈：修登录", short.ID: "ultrathink ultracode"}[id], e.get(id).Title; before != after {
			t.Errorf("%s renamed to %q", id, after)
		}
	}
	// Again: nothing left to do.
	if res = run(false); len(res.Todos) != 0 {
		t.Fatalf("second run = %+v", res)
	}
}
