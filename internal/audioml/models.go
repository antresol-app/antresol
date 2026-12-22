package audioml

// File is one file of a model, pinned.
type File struct {
	// Name is its name in the store and on a mirror.
	Name string
	// URL is where upstream has it, at a fixed revision.
	URL    string
	Size   int64
	SHA256 string
}

// Model is a set of files used together.
type Model struct {
	ID string
	// License is the SPDX expression of the files; Attribution is what to show
	// with it; Source is the page about them.
	License, Attribution, Source string
	Files                        []File
}

// Size is the download's size in bytes.
func (m Model) Size() (n int64) {
	for _, f := range m.Files {
		n += f.Size
	}
	return n
}

const (
	banditURL  = "https://huggingface.co/rostrumstudios/bandit-v2/resolve/45ebc82c605dd67b730a357ff0917cf1add6e2a6/"
	whisperURL = "https://huggingface.co/onnx-community/whisper-base/resolve/27a07b4b52b3a4c5886134bb4320e93e1a4bbc7c/onnx/"
)

// SpeechModel is the speech head of Bandit v2; Speech takes the path of its
// one file.
var SpeechModel = Model{
	ID:          "bandit-v2-speech",
	License:     "CC-BY-SA-4.0",
	Attribution: "Bandit v2 by Karn N. Watcharasupat, Chih-Wei Wu and Iroro Orife; ONNX export of its speech head by Rostrum",
	Source:      "https://zenodo.org/records/12701995",
	Files: []File{{
		Name: "bandit_v2_speech.onnx", URL: banditURL + "bandit_v2_speech.onnx",
		Size: 80780627, SHA256: "33a0c717281c33d582a6d958da12c7e50aa2a91281f0e8e525784b236bf509fb",
	}},
}

// LanguageModel is Whisper base, 8-bit (on test excerpts as sure as full
// precision, a quarter of the size); Languages takes the paths of its files in
// this order: encoder, decoder.
var LanguageModel = Model{
	ID:          "whisper-base",
	License:     "MIT AND Apache-2.0",
	Attribution: "Whisper by OpenAI (MIT); ONNX export by onnx-community (Apache-2.0)",
	Source:      "https://huggingface.co/onnx-community/whisper-base",
	Files: []File{
		{Name: "whisper-base-encoder.onnx", URL: whisperURL + "encoder_model_quantized.onnx",
			Size: 23201314, SHA256: "5862993336bf33acd23736071aae2b32261d3b1b2f37780194460d4ef974dd46"},
		{Name: "whisper-base-decoder.onnx", URL: whisperURL + "decoder_model_quantized.onnx",
			Size: 53310178, SHA256: "c859636f4463dd5a9ea752546c6c7badeb48ab3e22b340cafef08a15552fcb2e"},
	},
}
