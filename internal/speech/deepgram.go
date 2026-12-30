package speech

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
)

// Deepgram uses Deepgram's pre-recorded speech-to-text API. Filler words
// ("um", "uh") are kept by asking for them explicitly; Deepgram drops them
// otherwise.
type Deepgram struct {
	APIKey  string
	Model   string // defaults to nova-3
	BaseURL string // defaults to https://api.deepgram.com; tests point it elsewhere
	Client  *http.Client
}

func (d Deepgram) Transcribe(ctx context.Context, audio []byte, filename, contentType, lang string) ([]Word, error) {
	return d.listen(ctx, bytes.NewReader(audio), contentType, lang)
}

// TranscribeURL has Deepgram download the file (audio or video) itself.
func (d Deepgram) TranscribeURL(ctx context.Context, fileURL, lang string) ([]Word, error) {
	body, _ := json.Marshal(map[string]string{"url": fileURL})
	return d.listen(ctx, bytes.NewReader(body), "application/json", lang)
}

func (d Deepgram) listen(ctx context.Context, body io.Reader, contentType, lang string) ([]Word, error) {
	model := d.Model
	if model == "" {
		model = "nova-3"
	}
	q := url.Values{}
	q.Set("model", model)
	q.Set("filler_words", "true")
	q.Set("punctuate", "true")
	if lang != "" {
		q.Set("language", lang)
	}
	base := d.BaseURL
	if base == "" {
		base = "https://api.deepgram.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/listen?"+q.Encode(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Token "+d.APIKey)
	req.Header.Set("Content-Type", contentType)
	client := d.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("deepgram: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity {
		return nil, fmt.Errorf("%w: deepgram status %d: %.300s", ErrBadAudio, resp.StatusCode, raw)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("deepgram: status %d: %.300s", resp.StatusCode, raw)
	}
	var out struct {
		Results struct {
			Channels []struct {
				Alternatives []struct {
					Words []struct {
						Word           string  `json:"word"`
						PunctuatedWord string  `json:"punctuated_word"`
						Start          float64 `json:"start"`
						End            float64 `json:"end"`
					} `json:"words"`
				} `json:"alternatives"`
			} `json:"channels"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("deepgram: bad response: %w", err)
	}
	words := []Word{}
	if len(out.Results.Channels) == 0 || len(out.Results.Channels[0].Alternatives) == 0 {
		return words, nil
	}
	for _, w := range out.Results.Channels[0].Alternatives[0].Words {
		text := w.PunctuatedWord
		if text == "" {
			text = w.Word
		}
		words = append(words, Word{Text: text, Start: w.Start, End: w.End})
	}
	return words, nil
}

// ByLanguage sends each recording to the transcriber set for its language,
// or to Default when none is set.
type ByLanguage struct {
	Default Transcriber
	ByLang  map[string]Transcriber
}

func (b ByLanguage) Transcribe(ctx context.Context, audio []byte, filename, contentType, lang string) ([]Word, error) {
	if t, ok := b.ByLang[lang]; ok && t != nil {
		return t.Transcribe(ctx, audio, filename, contentType, lang)
	}
	return b.Default.Transcribe(ctx, audio, filename, contentType, lang)
}

func (b ByLanguage) TranscribeURL(ctx context.Context, fileURL, lang string) ([]Word, error) {
	t, ok := b.ByLang[lang]
	if !ok || t == nil {
		t = b.Default
	}
	u, ok := t.(URLTranscriber)
	if !ok {
		return nil, errors.New("this transcriber can't read links")
	}
	return u.TranscribeURL(ctx, fileURL, lang)
}

// Fallback tries Primary first and uses Backup when Primary fails for any
// reason other than an unreadable recording.
type Fallback struct {
	Primary, Backup Transcriber
	Log             *slog.Logger // optional; notes when the backup was used
}

func (f Fallback) Transcribe(ctx context.Context, audio []byte, filename, contentType, lang string) ([]Word, error) {
	words, err := f.Primary.Transcribe(ctx, audio, filename, contentType, lang)
	if err == nil || errors.Is(err, ErrBadAudio) || f.Backup == nil || ctx.Err() != nil {
		return words, err
	}
	if f.Log != nil {
		f.Log.Warn("speech: primary transcriber failed, using backup", "err", err)
	}
	return f.Backup.Transcribe(ctx, audio, filename, contentType, lang)
}

func (f Fallback) TranscribeURL(ctx context.Context, fileURL, lang string) ([]Word, error) {
	p, _ := f.Primary.(URLTranscriber)
	b, _ := f.Backup.(URLTranscriber)
	if p == nil {
		if b == nil {
			return nil, errors.New("no transcriber can read links")
		}
		return b.TranscribeURL(ctx, fileURL, lang)
	}
	words, err := p.TranscribeURL(ctx, fileURL, lang)
	if err == nil || errors.Is(err, ErrBadAudio) || b == nil || ctx.Err() != nil {
		return words, err
	}
	if f.Log != nil {
		f.Log.Warn("speech: primary transcriber failed on a link, using backup", "err", err)
	}
	return b.TranscribeURL(ctx, fileURL, lang)
}
