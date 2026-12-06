package relay

import "testing"

func TestFailoverAllowedByEndpoint(t *testing.T) {
	for _, kind := range []endpointKind{
		kindImagesGenerations, kindImagesEdits, kindImagesVariations,
		kindAudioSpeech, kindAudioTranscriptions, kindAudioTranslations,
	} {
		if failoverAllowed(kind) {
			t.Fatalf("%v 不应换渠道重试（会重复提交上游）", kind)
		}
	}
	for _, kind := range []endpointKind{kindChat, kindCompletions, kindEmbeddings, kindResponses} {
		if !failoverAllowed(kind) {
			t.Fatalf("%v 应保留换渠道能力", kind)
		}
	}
}
