package mcp

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/board"
)

// BoardPages renders one allowlisted board page to text. *board.PageReader is
// the implementation; the board process passes it in Options.Board.
type BoardPages interface {
	Read(ctx context.Context, path, rawQuery string) (board.Page, error)
}

type boardPageIn struct {
	Path  string `json:"path"`
	Query string `json:"query,omitempty"`
}

const (
	maxBoardPath  = 64
	maxBoardQuery = 2048
)

func boardPageDescription() string {
	return "Read one board page as text, as the board renders it now (headings, tables as rows, links as text). " +
		"Read-only. Allowed paths: " + strings.Join(board.ReadablePages(), ", ") + ". " +
		"Every other path, including each confirm page, is refused. " +
		"Forms, buttons, hidden inputs, nonces, approval hashes, confirmation tokens and scripts are removed from the text. " +
		"query is the URL query string without the leading ?, for example market=kr&board=buy; the page decides what it does with a parameter. " +
		"Text above " + strconv.Itoa(board.DefaultPageTextLimit) + " bytes ends with a [truncated: ...] line."
}

func registerBoardPage(s *gmcp.Server, pages BoardPages) {
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "board_page",
		Description: boardPageDescription(),
		InputSchema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"path":  strProp("Board page path, for example /movers"),
				"query": strProp("URL query string without the leading ?, for example market=kr&board=buy"),
			},
			Required:             []string{"path"},
			AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
		},
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in boardPageIn) (*gmcp.CallToolResult, any, error) {
		if len(in.Path) > maxBoardPath || len(in.Query) > maxBoardQuery {
			return nil, nil, errors.New("path or query is too long")
		}
		page, err := pages.Read(ctx, in.Path, in.Query)
		switch {
		case errors.Is(err, board.ErrPageNotReadable):
			return nil, nil, errors.New("path is not a readable board page; allowed: " + strings.Join(board.ReadablePages(), ", "))
		case err != nil:
			return nil, nil, err
		}
		text := page.Text
		if page.Status >= 400 {
			text = "HTTP " + strconv.Itoa(page.Status) + "\n" + text
		}
		return &gmcp.CallToolResult{
			IsError: page.Status >= 400,
			Content: []gmcp.Content{&gmcp.TextContent{Text: text}},
		}, nil, nil
	})
}
