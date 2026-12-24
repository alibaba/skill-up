package agent

import (
	"encoding/base64"
	"encoding/json"
	"slices"

	"github.com/alibaba/skill-up/internal/redact"
)

func redactValue(v any) any {
	switch value := v.(type) {
	case string:
		return redact.Content(value)
	case map[string]any:
		return redactArguments(value)
	case []any:
		if value == nil {
			return value
		}
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = redactValue(item)
		}
		return out
	case json.RawMessage:
		return json.RawMessage(redact.JSON(value))
	default:
		return v
	}
}

func redactArguments(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	out := make(map[string]any, len(value))
	for key, item := range value {
		out[redact.Text(key)] = redactValue(item)
	}
	return out
}

func redactSessionResult(result *SessionResult) {
	result.FinalMessage = redact.Content(result.FinalMessage)
	result.Stderr = redact.Content(result.Stderr)
	result.Model = redact.Text(result.Model)
	for i := range result.Warnings {
		result.Warnings[i] = redact.Text(result.Warnings[i])
	}
	result.Transcript = slices.Clone(result.Transcript)
	for i := range result.Transcript {
		message := &result.Transcript[i]
		message.Content = redact.Content(message.Content)
		if message.ToolCall != nil {
			call := *message.ToolCall
			call.ID = redact.Text(call.ID)
			call.Name = redact.Text(call.Name)
			call.Arguments = redactArguments(call.Arguments)
			message.ToolCall = &call
		}
		if message.ToolResult != nil {
			toolResult := *message.ToolResult
			toolResult.CallID = redact.Text(toolResult.CallID)
			toolResult.Status = redact.Text(toolResult.Status)
			toolResult.Content = redactValue(toolResult.Content)
			message.ToolResult = &toolResult
		}
	}
	if result.Artifacts != nil {
		result.Artifacts.Logs = redact.Content(result.Artifacts.Logs)
		result.Artifacts.WorkspaceDiff = redact.Text(result.Artifacts.WorkspaceDiff)
		for i := range result.Artifacts.Files {
			redactArtifactFile(&result.Artifacts.Files[i])
		}
	}
}

func redactArtifactFile(file *ArtifactFile) {
	file.Name = redact.Text(file.Name)
	file.Path = redact.Text(file.Path)
	file.URL = redact.Text(file.URL)
	file.Content = redact.Content(file.Content)
	if file.ContentBase64 == "" {
		return
	}
	data, err := base64.StdEncoding.DecodeString(file.ContentBase64)
	if err != nil {
		file.ContentBase64 = ""
		return
	}
	safe, err := redact.Artifact(data)
	if err != nil {
		file.ContentBase64 = ""
		return
	}
	file.ContentBase64 = base64.StdEncoding.EncodeToString(safe)
}

func (a *BaseAgent) finishSession(result **SessionResult, err *error) {
	a.annotateSessionResult(*result)
	*err = redact.Error(*err)
}
