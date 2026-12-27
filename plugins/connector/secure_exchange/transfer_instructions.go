package main

import "strings"

// transferInstructions describes the existing wire protocol without duplicating
// the temporary key or embedding it in a shell command.
type transferInstructions struct {
	Method        string            `json:"method"`
	Headers       map[string]string `json:"headers"`
	Body          string            `json:"body"`
	SuccessStatus []int             `json:"success_status"`
	CLIOrigin     string            `json:"cli_origin"`
	CLIExample    string            `json:"cli_example"`
	Note          string            `json:"note"`
}

// describeGrant keeps the mounted and standalone guidance consistent with
// the CLI and public endpoint. Only grant.Key contains the capability.
func describeGrant(id string, grant *transferGrant) {
	root := strings.TrimSuffix(grant.URL, "/public")
	prefix := "X-"
	cliOrigin := strings.TrimSuffix(root, base)
	if strings.HasSuffix(root, mount) {
		prefix = "X-Connector-"
		cliOrigin = root
	}
	if !strings.HasPrefix(cliOrigin, "https://") {
		cliOrigin = "https://<your-wick-origin>" + cliOrigin
	}
	info := &transferInstructions{
		Method: "POST",
		Headers: map[string]string{
			prefix + "Exchange-ID":     id,
			prefix + "Exchange-Action": grant.Action,
			prefix + "Exchange-Key":    "<transfer.key from private credential file>",
		},
		CLIOrigin: cliOrigin,
		Note: "Set EXCHANGE_URL to cli_origin, TRANSFER_ID to receipt.id and KEY_FILE to a private 0600 file containing transfer.key. " +
			"403: check exact header names and public mount permission. 404: check receipt ID, key, direction, readiness and expiry. " +
			"Keep key and payload out of chat, logs, URLs and shell arguments.",
	}
	if grant.Action == "send" {
		info.Headers[prefix+"Exchange-Name"] = "<URL-encoded original filename>"
		info.Headers["Content-Type"] = "application/octet-stream"
		info.Body = "Raw file bytes only; do not wrap in JSON or multipart/form-data. Maximum 64 KiB for terminal upload."
		info.SuccessStatus = []int{204}
		info.CLIExample = `wick-exchange send "$TRANSFER_ID" filename.ext --transfer-key-file "$KEY_FILE" < "$INPUT_FILE"`
		if grant.PasswordMode == "custom" {
			info.Headers[prefix+"Password-Bytes"] = "<custom password UTF-8 byte count (10–72)>"
			info.Body = "Raw custom password bytes followed immediately by raw file bytes; combined maximum 64 KiB. No JSON or multipart."
			info.CLIExample = `wick-exchange send "$TRANSFER_ID" filename.ext --transfer-key-file "$KEY_FILE" --password-file "$PASSWORD_FILE" < "$INPUT_FILE"`
		}
	} else {
		info.Body = "Empty request body. Response contains raw file bytes; save directly to a private file. Helper checks filename with action info first."
		info.SuccessStatus = []int{200}
		info.CLIExample = `wick-exchange receive "$TRANSFER_ID" --transfer-key-file "$KEY_FILE"`
	}
	grant.Request = info
}
