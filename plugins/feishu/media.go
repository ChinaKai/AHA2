package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	"github.com/larksuite/oapi-sdk-go/v3/channel/normalize"
	channeltypes "github.com/larksuite/oapi-sdk-go/v3/channel/types"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

const maxMediaFileBytes int64 = 25 << 20
const maxMediaImageBytes int64 = 10 * 1000 * 1000

var errMediaSize = errors.New("resource_size_invalid")
var errMediaType = errors.New("resource_type_unsupported")

type mediaFailure struct {
	code  string
	cause error
}

func (failure mediaFailure) Error() string { return failure.code }
func (failure mediaFailure) Unwrap() error { return failure.cause }

type runtimeStatusError int

func (status runtimeStatusError) Error() string { return fmt.Sprintf("runtime status %d", status) }

func mediaStageError(stage string, err error) error {
	if err == nil {
		return nil
	}
	var existing mediaFailure
	if errors.As(err, &existing) {
		return err
	}
	var sendFailure deliverySendFailure
	if errors.As(err, &sendFailure) {
		return err
	}
	code := "media_" + stage + "_failed"
	var status runtimeStatusError
	if errors.As(err, &status) {
		code = fmt.Sprintf("media_%s_http_%d", stage, status)
	}
	return mediaFailure{code: code, cause: err}
}

func mediaProviderError(stage string, status, code int) error {
	// An upload can be the first request rejected for monthly quota.
	// Preserve the same HTTP certainty rules as a message rejection.
	if code == 99991403 && (stage == "upload_image" || stage == "upload_file") {
		return providerDeliveryFailure(stage, status, code)
	}
	if code > 0 && code <= 999999999 {
		return mediaFailure{code: fmt.Sprintf("media_%s_provider_%d", stage, code)}
	}
	if status < 200 || status >= 300 {
		return mediaStageError(stage, runtimeStatusError(status))
	}
	return mediaStageError(stage, errors.New("invalid media response"))
}

var inboundImageReference = regexp.MustCompile(`!\[[^\]\r\n]*\]\(([^)\r\n]+)\)`)

func normalizedInboundMedia(message *channeltypes.NormalizedMessage, selfBotOpenID ...string) (string, []map[string]any) {
	content, sourceResources := repairedInboundPost(message)
	var fileMetadata struct {
		Name     string          `json:"file_name"`
		MIMEType string          `json:"mime_type"`
		FileSize json.RawMessage `json:"file_size"`
		Size     json.RawMessage `json:"size"`
	}
	if message.RawContentType == "file" {
		content = "[文件附件]"
		if event, ok := message.RawEvent.(*larkim.P2MessageReceiveV1); ok && event.Event != nil && event.Event.Message != nil {
			_ = json.Unmarshal([]byte(optionalString(event.Event.Message.Content)), &fileMetadata)
		}
		if len(sourceResources) == 0 {
			sourceResources = []channeltypes.Resource{{Type: "file", FileName: fileMetadata.Name}}
		}
	}
	if message.RawContentType == "interactive" {
		if event, ok := message.RawEvent.(*larkim.P2MessageReceiveV1); ok && event.Event != nil && event.Event.Message != nil {
			if text := interactiveCardText(optionalString(event.Event.Message.Content)); text != "" {
				content = text
			}
		}
	}
	resources := make([]map[string]any, 0, len(sourceResources))
	imageKeys := make(map[string]bool)
	for _, resource := range sourceResources {
		item := map[string]any{"type": resource.Type, "file_key": resource.FileKey, "file_name": resource.FileName}
		if message.RawContentType == "file" && resource.Type == "file" {
			item["mime_type"] = fileMetadata.MIMEType
			size := fileMetadata.FileSize
			if len(size) == 0 {
				size = fileMetadata.Size
			}
			if value, err := strconv.ParseInt(strings.Trim(string(size), `"`), 10, 64); err == nil && value >= 0 {
				item["size"] = strconv.FormatInt(value, 10)
			}
		}
		resources = append(resources, item)
		if resource.Type == "image" && resource.FileKey != "" {
			imageKeys[resource.FileKey] = true
		}
	}
	content = inboundImageReference.ReplaceAllStringFunc(content, func(reference string) string {
		match := inboundImageReference.FindStringSubmatch(reference)
		if imageKeys[match[1]] {
			return "[图片附件]"
		}
		return reference
	})
	for _, resource := range sourceResources {
		if resource.FileKey != "" {
			content = strings.ReplaceAll(content, resource.FileKey, "[附件]")
		}
	}
	selfID := ""
	if len(selfBotOpenID) > 0 {
		selfID = strings.TrimSpace(selfBotOpenID[0])
	}
	content = replaceInboundMentionKeys(content, message.Mentions, selfID)
	return strings.TrimSpace(content), resources
}

func replaceInboundMentionKeys(content string, mentions []channeltypes.Mention, selfID string) string {
	// Match longer keys first so @_user_1 cannot consume the start of @_user_10.
	mentions = slices.Clone(mentions)
	slices.SortStableFunc(mentions, func(a, b channeltypes.Mention) int {
		return len(b.Key) - len(a.Key)
	})
	replacements := make([]string, 0, 2*len(mentions))
	for _, mention := range mentions {
		if mention.Key == "" {
			continue
		}
		externalID := strings.TrimSpace(mention.OpenID)
		if externalID == "" {
			externalID = strings.TrimSpace(mention.UserID)
		}
		if selfID != "" && externalID == selfID {
			replacements = append(replacements, mention.Key, "")
			continue
		}
		name := strings.TrimSpace(mention.Name)
		if name == "" {
			name = "群成员"
			if mention.IsBot {
				name = "群机器人"
			}
		}
		replacements = append(replacements, mention.Key, "@"+name)
	}
	if len(replacements) == 0 {
		return content
	}
	return strings.NewReplacer(replacements...).Replace(content)
}

func repairedInboundPost(message *channeltypes.NormalizedMessage) (string, []channeltypes.Resource) {
	if message == nil {
		return "", nil
	}
	if message.RawContentType != "post" {
		return message.Content, message.Resources
	}
	event, ok := message.RawEvent.(*larkim.P2MessageReceiveV1)
	if !ok || event.Event == nil || event.Event.Message == nil || event.Event.Message.Content == nil {
		return message.Content, message.Resources
	}
	raw := []byte(*event.Event.Message.Content)
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return message.Content, message.Resources
	}
	if body["content"] != nil || body["content_v2"] != nil {
		body = map[string]any{"zh_cn": body}
	} else if len(message.Mentions) == 0 {
		return message.Content, message.Resources
	}
	if len(message.Mentions) != 0 {
		restorePostMentionKeys(body, message.Mentions)
	}
	wrapped, err := json.Marshal(body)
	if err != nil {
		return message.Content, message.Resources
	}
	content, resources := normalize.ParseContent("post", string(wrapped))
	if content == "[rich text message]" && len(resources) == 0 {
		return message.Content, message.Resources
	}
	return content, resources
}

// The SDK renders an at node as either "@name" or "@" + user_id.
// Preserve structured keys until replaceInboundMentionKeys so literal names
// in the surrounding text are never used to identify or remove a mention.
func restorePostMentionKeys(body map[string]any, mentions []channeltypes.Mention) {
	keys := make(map[string]string)
	for _, m := range mentions {
		if m.Key != "" {
			keys[m.Key] = m.Key
			if m.OpenID != "" {
				keys[m.OpenID] = m.Key
			}
		}
	}
	for _, locale := range body {
		post, _ := locale.(map[string]any)
		paragraphs, _ := post["content_v2"].([]any)
		if len(paragraphs) == 0 {
			paragraphs, _ = post["content"].([]any)
		}
		for _, paragraph := range paragraphs {
			nodes, _ := paragraph.([]any)
			for i, node := range nodes {
				el, _ := node.(map[string]any)
				id, _ := el["user_id"].(string)
				if el["tag"] == "at" && keys[id] != "" {
					nodes[i] = map[string]any{"tag": "text", "text": keys[id]}
				}
			}
		}
	}
}

func normalizedInboundMentions(message *channeltypes.NormalizedMessage, selfBotOpenID ...string) []map[string]any {
	selfID := ""
	if len(selfBotOpenID) > 0 {
		selfID = strings.TrimSpace(selfBotOpenID[0])
	}
	return (inboundBotIdentity{}).inboundMentions(message, selfID)
}

func (bot inboundBotIdentity) inboundMentions(message *channeltypes.NormalizedMessage, selfID string) []map[string]any {
	result := []map[string]any{}
	for i, mention := range message.Mentions {
		if mention.Key == "@_all" || mention.Key == "@all" {
			continue
		}
		externalID := strings.TrimSpace(mention.OpenID)
		if externalID == "" {
			externalID = strings.TrimSpace(mention.UserID)
		}
		if externalID == "" {
			continue
		}
		if selfID != "" && externalID == selfID {
			continue
		}
		item := map[string]any{
			"external_user_id": externalID,
			"display_name":     strings.TrimSpace(mention.Name),
			"is_bot":           mention.IsBot,
		}
		// A user_id fallback remains useful for contacts, but must never
		// impersonate the configured owner's Open ID. New cores supply the hint.
		if message.ChatType == "group" && externalID == bot.wakeOwners[message.ChatID] {
			if mention.OpenID != externalID {
				continue
			}
			item["key"] = mention.Key
		}
		// Older cores reject unknown JSON fields.
		if bot.reportMentionProof && bot.verifiedBotMention(message, i) {
			item["feishu_bot_app_id"] = bot.appID
		}
		result = append(result, item)
	}
	return result
}

func restoreInboundMentionTypes(message *channeltypes.NormalizedMessage) {
	if message == nil {
		return
	}
	event, ok := message.RawEvent.(*larkim.P2MessageReceiveV1)
	if !ok || event.Event == nil || event.Event.Message == nil {
		return
	}
	for index, mention := range event.Event.Message.Mentions {
		if index >= len(message.Mentions) || mention == nil || mention.MentionedType == nil {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(*mention.MentionedType), "bot") {
			message.Mentions[index].IsBot = true
		}
	}
}

func inboundSenderType(message *channeltypes.NormalizedMessage) string {
	if message != nil {
		if event, ok := message.RawEvent.(*larkim.P2MessageReceiveV1); ok && event != nil && event.Event != nil && event.Event.Sender != nil {
			if kind := strings.ToLower(optionalString(event.Event.Sender.SenderType)); kind != "" {
				return kind
			}
		}
	}
	return "unknown"
}

func inboundSenderIsBot(message *channeltypes.NormalizedMessage) bool {
	return inboundSenderType(message) != "user"
}

// Card values, URLs and action payloads are excluded. Only visible card text
// and layout containers are traversed.
func interactiveCardText(raw string) string {
	var card any
	if json.Unmarshal([]byte(raw), &card) != nil {
		return ""
	}
	return strings.Join(appendInteractiveCardText(nil, card), "\n")
}

func appendInteractiveCardText(lines []string, value any) []string {
	switch node := value.(type) {
	case string:
		if text := strings.TrimSpace(node); text != "" {
			lines = append(lines, text)
		}
	case []any:
		for _, child := range node {
			lines = appendInteractiveCardText(lines, child)
		}
	case map[string]any:
		if node["tag"] == "table" {
			return appendInteractiveTableText(lines, node)
		}
		for _, key := range []string{
			"header", "title", "subtitle", "body", "elements", "columns",
			"text", "content", "fields", "actions", "options", "label", "display_name",
		} {
			lines = appendInteractiveCardText(lines, node[key])
		}
	}
	return lines
}

func appendInteractiveTableText(lines []string, table map[string]any) []string {
	appendRow := func(cells []string) {
		if strings.Join(cells, "") != "" {
			lines = append(lines, strings.Join(cells, " | "))
		}
	}
	columns, _ := table["columns"].([]any)
	var keys, headings []string
	for _, item := range columns {
		column, _ := item.(map[string]any)
		key, _ := column["name"].(string)
		if key == "" {
			continue
		}
		keys = append(keys, key)
		headings = append(headings, strings.Join(appendInteractiveCardText(nil, column["display_name"]), " "))
	}
	appendRow(headings)

	rows, _ := table["rows"].([]any)
	for _, item := range rows {
		row, _ := item.(map[string]any)
		cells := make([]string, 0, len(keys))
		for _, key := range keys {
			switch cell := row[key].(type) {
			case float64, bool:
				cells = append(cells, fmt.Sprint(cell))
			default:
				cells = append(cells, strings.Join(appendInteractiveCardText(nil, cell), " "))
			}
		}
		appendRow(cells)
	}
	return lines
}

type limitedMediaBody struct {
	io.ReadCloser
	remaining int64
}

func (body *limitedMediaBody) Read(buffer []byte) (int, error) {
	if body.remaining <= 0 {
		var probe [1]byte
		count, err := body.ReadCloser.Read(probe[:])
		if count > 0 {
			return 0, errMediaSize
		}
		return 0, err
	}
	if int64(len(buffer)) > body.remaining {
		buffer = buffer[:body.remaining]
	}
	count, err := body.ReadCloser.Read(buffer)
	body.remaining -= int64(count)
	return count, err
}

type mediaHTTPClient struct {
	client interface {
		Do(*http.Request) (*http.Response, error)
	}
}

func (client mediaHTTPClient) Do(request *http.Request) (*http.Response, error) {
	response, err := client.client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode == http.StatusOK && strings.Contains(request.URL.Path, "/im/v1/messages/") && strings.Contains(request.URL.Path, "/resources/") {
		limit := maxMediaFileBytes
		if request.URL.Query().Get("type") == "image" {
			limit = maxMediaImageBytes
		}
		if response.ContentLength > limit {
			response.Body.Close()
			return nil, errMediaSize
		}
		response.Body = &limitedMediaBody{ReadCloser: response.Body, remaining: limit}
	}
	return response, nil
}

func (c *runtimeClient) downloadResource(ctx context.Context, client *lark.Client, item command) error {
	kind := stringValue(item.Payload, "resource_type")
	if kind != "image" && kind != "file" {
		return errMediaType
	}
	operationCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if err := c.progress(operationCtx, item, map[string]any{"status": "downloading"}); err != nil {
		return mediaStageError("progress", err)
	}
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-operationCtx.Done():
				return
			case <-ticker.C:
				_ = c.progress(operationCtx, item, map[string]any{"status": "downloading"})
			}
		}
	}()
	request := larkim.NewGetMessageResourceReqBuilder().MessageId(stringValue(item.Payload, "message_id")).FileKey(stringValue(item.Payload, "resource_key")).Type(kind).Build()
	response, err := client.Im.V1.MessageResource.Get(operationCtx, request)
	if err != nil {
		return mediaStageError("download", err)
	}
	if !response.Success() || response.File == nil {
		return mediaProviderError("download", response.StatusCode, response.Code)
	}
	limit := maxMediaFileBytes
	if kind == "image" {
		limit = maxMediaImageBytes
	}
	content, err := io.ReadAll(io.LimitReader(response.File, limit+1))
	if err != nil {
		return mediaStageError("download", err)
	}
	if len(content) == 0 || int64(len(content)) > limit {
		return errMediaSize
	}
	name := stringValue(item.Payload, "file_name")
	if name == "" {
		name = response.FileName
	}
	if kind == "image" {
		mediaType := http.DetectContentType(content)
		if !supportedImage(mediaType) {
			return errMediaType
		}
		name = "image." + strings.TrimPrefix(mediaType, "image/")
	}
	if name == "" {
		name = "attachment"
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	field, err := form.CreateFormFile("file", name)
	if err != nil {
		return err
	}
	if _, err = field.Write(content); err != nil {
		return err
	}
	if err = form.Close(); err != nil {
		return err
	}
	upload, err := http.NewRequestWithContext(operationCtx, http.MethodPost, c.baseURL+"/api/channel-runtime/v1/commands/"+item.ID+"/attachment", &body)
	if err != nil {
		return err
	}
	upload.Header.Set("Authorization", "Bearer "+c.token)
	upload.Header.Set("X-AHA-Lease-ID", item.LeaseID)
	upload.Header.Set("Content-Type", form.FormDataContentType())
	result, err := c.http.Do(upload)
	if err != nil {
		return mediaStageError("transfer", err)
	}
	defer result.Body.Close()
	if result.StatusCode < 200 || result.StatusCode >= 300 {
		var failure struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(result.Body, 4096)).Decode(&failure)
		if failure.Error == errMediaSize.Error() {
			return errMediaSize
		}
		if failure.Error == errMediaType.Error() {
			return errMediaType
		}
		return mediaStageError("transfer", runtimeStatusError(result.StatusCode))
	}
	return nil
}

func mediaErrorCode(err error) string {
	if errors.Is(err, errMediaSize) {
		return errMediaSize.Error()
	}
	if errors.Is(err, errMediaType) {
		return errMediaType.Error()
	}
	var failure mediaFailure
	if errors.As(err, &failure) {
		return failure.code
	}
	var sendFailure deliverySendFailure
	if errors.As(err, &sendFailure) {
		return sendFailure.code
	}
	return "resource_download_failed"
}

func supportedImage(mediaType string) bool {
	switch mediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}

func (c *runtimeClient) recordMedia(ctx context.Context, item delivery, attachmentID, kind, key string) error {
	return c.request(ctx, http.MethodPost, "/api/channel-runtime/v1/deliveries/"+item.ID+"/media", map[string]any{
		"schema_version": 1, "lease_id": item.LeaseID, "attachment_id": attachmentID,
		"resource_type": kind, "resource_key": key,
	}, &map[string]any{})
}

func (c *runtimeClient) sendAttachmentDelivery(ctx context.Context, client *lark.Client, item delivery) (deliverySendResult, error) {
	operationCtx, cancel := context.WithTimeout(ctx, 80*time.Second)
	defer cancel()
	if err := c.recordMedia(operationCtx, item, "", "", ""); err != nil {
		return deliverySendResult{}, mediaStageError("record", err)
	}
	kind, key := stringValue(item.SemanticPayload, "provider_resource_type"), stringValue(item.SemanticPayload, "provider_resource_key")
	if key == "" {
		request, err := http.NewRequestWithContext(operationCtx, http.MethodGet, c.baseURL+"/api/channel-runtime/v1/deliveries/"+item.ID+"/attachment", nil)
		if err != nil {
			return deliverySendResult{}, err
		}
		request.Header.Set("Authorization", "Bearer "+c.token)
		request.Header.Set("X-AHA-Lease-ID", item.LeaseID)
		response, err := c.http.Do(request)
		if err != nil {
			return deliverySendResult{}, mediaStageError("read", err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return deliverySendResult{}, mediaStageError("read", runtimeStatusError(response.StatusCode))
		}
		if response.ContentLength > maxMediaFileBytes {
			return deliverySendResult{}, errMediaSize
		}
		content, err := io.ReadAll(io.LimitReader(response.Body, maxMediaFileBytes+1))
		if err != nil {
			return deliverySendResult{}, mediaStageError("read", err)
		}
		if len(content) == 0 || int64(len(content)) > maxMediaFileBytes {
			return deliverySendResult{}, errMediaSize
		}
		kind = "file"
		if supportedImage(http.DetectContentType(content)) && int64(len(content)) <= maxMediaImageBytes {
			kind = "image"
		}
		if kind == "image" {
			request := larkim.NewCreateImageReqBuilder().Body(larkim.NewCreateImageReqBodyBuilder().ImageType("message").Image(bytes.NewReader(content)).Build()).Build()
			response, err := client.Im.V1.Image.Create(operationCtx, request)
			if err != nil {
				return deliverySendResult{}, mediaStageError("upload_image", err)
			}
			if !response.Success() || response.Data == nil || response.Data.ImageKey == nil {
				return deliverySendResult{}, mediaProviderError("upload_image", response.StatusCode, response.Code)
			}
			key = *response.Data.ImageKey
		} else {
			name := stringValue(item.SemanticPayload, "name")
			if name == "" {
				name = "attachment"
			}
			request := larkim.NewCreateFileReqBuilder().Body(larkim.NewCreateFileReqBodyBuilder().FileType("stream").FileName(name).File(bytes.NewReader(content)).Build()).Build()
			response, err := client.Im.V1.File.Create(operationCtx, request)
			if err != nil {
				return deliverySendResult{}, mediaStageError("upload_file", err)
			}
			if !response.Success() || response.Data == nil || response.Data.FileKey == nil {
				return deliverySendResult{}, mediaProviderError("upload_file", response.StatusCode, response.Code)
			}
			key = *response.Data.FileKey
		}
		if key == "" {
			return deliverySendResult{}, fmt.Errorf("media_upload_failed")
		}
		if err := c.recordMedia(operationCtx, item, "", kind, key); err != nil {
			return deliverySendResult{}, mediaStageError("record", err)
		}
	}
	item.SemanticPayload = map[string]any{"kind": "provider_media", "resource_type": kind, "resource_key": key}
	sent, err := sendDelivery(operationCtx, client, item)
	return sent, mediaStageError("send", err)
}

func deliveryImageItems(payload map[string]any) []map[string]any {
	raw, _ := json.Marshal(payload["image_attachments"])
	var images []map[string]any
	if json.Unmarshal(raw, &images) != nil {
		return nil
	}
	return images
}

func deliveryProviderImageKeys(payload map[string]any) map[string]string {
	keys := map[string]string{}
	raw, _ := json.Marshal(payload["provider_image_keys"])
	_ = json.Unmarshal(raw, &keys)
	return keys
}

func (c *runtimeClient) uploadDeliveryImage(ctx context.Context, client *lark.Client, item delivery, attachmentID string) (string, error) {
	if err := c.recordMedia(ctx, item, attachmentID, "", ""); err != nil {
		return "", mediaStageError("record", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/channel-runtime/v1/deliveries/"+item.ID+"/attachment?attachment_id="+url.QueryEscape(attachmentID), nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("X-AHA-Lease-ID", item.LeaseID)
	response, err := c.http.Do(request)
	if err != nil {
		return "", mediaStageError("read", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", mediaStageError("read", runtimeStatusError(response.StatusCode))
	}
	if response.ContentLength > maxMediaImageBytes {
		return "", errMediaSize
	}
	content, err := io.ReadAll(io.LimitReader(response.Body, maxMediaImageBytes+1))
	if err != nil {
		return "", mediaStageError("read", err)
	}
	if len(content) == 0 || int64(len(content)) > maxMediaImageBytes || !supportedImage(http.DetectContentType(content)) {
		return "", errMediaType
	}
	upload := larkim.NewCreateImageReqBuilder().Body(larkim.NewCreateImageReqBodyBuilder().ImageType("message").Image(bytes.NewReader(content)).Build()).Build()
	result, err := client.Im.V1.Image.Create(ctx, upload)
	if err != nil {
		return "", mediaStageError("upload_image", err)
	}
	if !result.Success() || result.Data == nil || result.Data.ImageKey == nil {
		return "", mediaProviderError("upload_image", result.StatusCode, result.Code)
	}
	key := *result.Data.ImageKey
	if key == "" {
		return "", mediaStageError("upload_image", errors.New("empty image key"))
	}
	if err := c.recordMedia(ctx, item, attachmentID, "image", key); err != nil {
		return "", mediaStageError("record", err)
	}
	return key, nil
}

func (c *runtimeClient) sendOutreachImageDelivery(ctx context.Context, client *lark.Client, item delivery) (deliverySendResult, error) {
	operationCtx, cancel := context.WithTimeout(ctx, 80*time.Second)
	defer cancel()
	images := deliveryImageItems(item.SemanticPayload)
	keys := deliveryProviderImageKeys(item.SemanticPayload)
	orderedKeys := make([]string, 0, len(images))
	for _, image := range images {
		attachmentID := stringValue(image, "attachment_id")
		if attachmentID == "" {
			return deliverySendResult{}, mediaStageError("read", errors.New("missing attachment id"))
		}
		key := keys[attachmentID]
		if key == "" {
			var err error
			key, err = c.uploadDeliveryImage(operationCtx, client, item, attachmentID)
			if err != nil {
				return deliverySendResult{}, err
			}
		}
		orderedKeys = append(orderedKeys, key)
	}
	content, err := renderOutreachImagePost(item.SemanticPayload, item.Target, orderedKeys)
	if err != nil {
		return deliverySendResult{}, err
	}
	sent, err := sendRenderedDelivery(operationCtx, client, item, "post", content)
	return sent, mediaStageError("send", err)
}

// No native message is sent. Only the core can consume this lease and
// submit the authorized message after all image keys have been recorded.
func (c *runtimeClient) uploadForWebhook(ctx context.Context, client *lark.Client, item delivery) {
	op, cancel := context.WithTimeout(ctx, 80*time.Second)
	defer cancel()
	var ids []string
	raw, _ := json.Marshal(item.SemanticPayload["upload_ids"])
	code := "feishu_webhook_image_unavailable"
	if json.Unmarshal(raw, &ids) == nil && len(ids) > 0 {
		code = "feishu_webhook_upload_complete"
		for _, id := range ids {
			if _, err := c.uploadDeliveryImage(op, client, item, id); err != nil {
				code = "feishu_webhook_image_unavailable"
				break
			}
		}
	}
	_ = c.request(ctx, http.MethodPost, "/api/channel-runtime/v1/deliveries/"+item.ID+"/nack", map[string]any{
		"schema_version": 1, "lease_id": item.LeaseID, "error_code": code, "outcome_certainty": "confirmed_failure", "permanent": true,
	}, &map[string]any{})
}
