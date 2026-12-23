package mcp

import (
	"context"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type quizArchiveIn struct {
	QuestionIDs []int64 `json:"question_ids"`
	Action      string  `json:"action"`
	Reason      string  `json:"reason,omitempty"`
	Note        *string `json:"note,omitempty"`
	Actor       *string `json:"actor,omitempty"`
}

type quizArchiveOut struct {
	Results []predictions.QuizArchiveResult `json:"results"`
}

func registerQuizArchive(s *gmcp.Server, store QuizStore) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "quiz_archive",
		Description: "Archive or restore quiz questions as one transaction. Already matching questions are unchanged. Archived questions remain playable by id. Keep notes free of answers.",
		InputSchema: closedObject([]string{"question_ids", "action"}, map[string]*jsonschema.Schema{
			"question_ids": {Type: "array", MinItems: intPtr(1), MaxItems: intPtr(predictions.MaxQuizArchiveIDs),
				UniqueItems: true, Items: quizIDProp("Question id.")},
			"action": enumProp("Archive or restore.", predictions.QuizArchived, predictions.QuizRestored),
			"reason": enumProp("Required when archiving. Omit when restoring.", "repeat", "outdated", "operator_request"),
			"note":   textProp(predictions.MaxQuizArchiveNote, "Optional operator note. Do not include the key."),
			"actor": {Type: "string", MinLength: intPtr(1), MaxLength: intPtr(predictions.MaxAuthor),
				Description: "Writer name. Required unless supplied by the verified Access audience mapping."},
		}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in quizArchiveIn) (*gmcp.CallToolResult, any, error) {
		actor, err := quizWriterAuthor(ctx, in.Actor)
		if err != nil {
			return nil, nil, err
		}
		results, err := store.ChangeQuizArchive(ctx, predictions.QuizArchiveChange{
			QuestionIDs: in.QuestionIDs, Action: in.Action, Reason: in.Reason, Note: in.Note, Actor: actor,
		})
		if err != nil {
			return nil, nil, writeUnsaved(quizStoreError(err), "")
		}
		return nil, quizArchiveOut{Results: results}, nil
	})
}
