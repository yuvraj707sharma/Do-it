package session

import "testing"

func TestIsMostlyGibberishDocument(t *testing.T) {
	clean := "[Document: resume.pdf (PDF, up to 7 pages/slides)]\nTushar Jain\nComputer Science\nProjects: Dual-UUV Maritime Surveillance\nSkills: C, C++, Python, SQL"
	if IsMostlyGibberishDocument(clean) {
		t.Fatalf("clean resume text flagged as gibberish")
	}

	junk := "[Document: yash.pdf (PDF, up to 7 pages/slides)]\n-27;@EJOTY^chmrw|{}\x01\x02\x03%%%%~~~~`````||||####"
	if !IsMostlyGibberishDocument(junk) {
		t.Fatalf("binary-looking extract should be gibberish")
	}

	cidJunk := "[Document: _yash_khandelwal_resume.pdf.pdf (PDF, up to 7 pages/slides)]\n-27;@EJOTY^chmrw| %+28>ELRY`gnu|&/8AKT]gqz!-8COZfr~ -;HUcq~ +:IXgw'7HYj{+=Oat2FZn F 3 6 > ! F 6 6 T = > 5 : 6 > ! 9 < 7 > 9 7 9 8 3 > 9 < 9 7 : > 3 > 9 < : < 9 F > = M : < 3 = M G 3 6 3 6 3 > J M 3 = 9 F 8 > = M 8 > 6 9 1 2 8 1 = F = 3 8 1 < 3 1 2 > > < : < > F 3 9 P"
	if !IsMostlyGibberishDocument(cidJunk) {
		t.Fatalf("CID-shifted printable ASCII PDF garbage should be flagged as gibberish")
	}

	spacedResume := "[Document: resume (1).pdf (PDF, up to 7 pages/slides)]\nTU SHAR JAIN Com p u ter Sci e n ce & Bu s in e s s Sy s tem s St u d e n t | Fu ll Sta ck & Sy s tem s Bu ilder jain t0910@ g mail .c o m"
	if IsMostlyGibberishDocument(spacedResume) {
		t.Fatalf("spaced real resume text must NOT be flagged as gibberish")
	}
}

func TestEmailPushMuteCommand(t *testing.T) {
	if !isEmailPushMuteCommand("bhai jese hi koi mail aata hai ye bhej deta hai whatsapp pe i want tabhi bole jab mai puchu mail kya aaya hai") {
		t.Fatalf("expected tushar-style mute phrase to match")
	}
	if !isEmailPushMuteCommand("stop email alerts") {
		t.Fatalf("expected stop email alerts")
	}
	if isEmailPushMuteCommand("enable email alerts") {
		t.Fatalf("enable should not match mute")
	}
	if !isEmailPushUnmuteCommand("enable email alerts") {
		t.Fatalf("expected unmute phrase")
	}
}

func TestParseResponsesPayload_ReasoningExhaustedSetsEmptyOutput(t *testing.T) {
	client := NewMetaChatClient("test-key", "https://api.meta.ai/v1")
	payload := []byte(`{
		"output": [{"type": "reasoning", "encrypted_content": "enc123"}],
		"usage": {
			"input_tokens": 9000,
			"output_tokens": 2048,
			"output_tokens_details": {"reasoning_tokens": 2041}
		}
	}`)
	res, err := client.parseResponsesPayload(payload, ModelTier2Spark)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.EmptyOutput {
		t.Fatalf("expected EmptyOutput=true when reasoning exhausts output with zero reply/tool calls")
	}
}
