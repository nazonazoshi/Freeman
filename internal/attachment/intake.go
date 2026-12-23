package attachment

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	// 画像の寸法取得と全体デコードに使うデコーダーを登録する。
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	// WebP の寸法取得と全体デコードに使うデコーダーを登録する。
	// 標準の image パッケージには WebP のデコーダーが無いため外部実装を使う。
	_ "golang.org/x/image/webp"
)

// textMimeTypes は拡張子ごとに受け付けるテキストの MIME タイプ。
var textMimeTypes = map[string][]string{
	"txt": {"text/plain"},
	"md":  {"text/markdown", "text/plain"},
	"csv": {"text/csv", "text/x-csv", "application/csv", "text/plain"},
}

// imageMimeTypes は拡張子ごとに受け付ける画像の MIME タイプ。
var imageMimeTypes = map[string][]string{
	"jpg":  {"image/jpeg"},
	"jpeg": {"image/jpeg"},
	"png":  {"image/png"},
	"webp": {"image/webp"},
	"gif":  {"image/gif"},
}

// imageFormats は画像デコーダーが返す形式名と MIME タイプの対応。
var imageFormats = map[string]string{
	"jpeg": "image/jpeg",
	"png":  "image/png",
	"webp": "image/webp",
	"gif":  "image/gif",
}

// dataURLMimeTypes は data URL として送信できる画像の MIME タイプ。
var dataURLMimeTypes = []string{"image/jpeg", "image/png", "image/webp", "image/gif"}

// Meta は添付のメタデータ。DB の attachments 行に対応する。
type Meta struct {
	ID         string
	SessionID  string
	Kind       string
	Filename   string
	MIME       string
	SizeBytes  int64
	SHA256     string
	Width      *int
	Height     *int
	StorageKey string
}

// Resolver は添付 ID からメタデータを引く。DB には添付パッケージから依存しない。
type Resolver interface {
	Attachment(ctx context.Context, id string) (*Meta, error)
}

// Intake は 1 セッション分の添付原本の検証・保存・読み取りを担う。
type Intake struct {
	directory    string
	maxFileBytes int64
}

// PixelBudget は 1 リクエストで受け付ける画像の総画素数を追跡する。
//
// 画像 1 枚のデコード結果は RGBA で画素あたり 4 バイトを占める。添付は 1 枚ずつ順に
// デコードし、リクエスト合計を MaxRequestImagePixels に抑えることで、ピークメモリが
// 同梱枚数に比例しないようにする。
type PixelBudget struct {
	used int
}

// NewPixelBudget は空の PixelBudget を作る。
func NewPixelBudget() *PixelBudget { return &PixelBudget{} }

// Consume は画像 1 枚分の画素数を予算へ加える。合計が上限を超えると拒否を返す。
//
// 画像全体のデコード前に呼び、上限超過のリクエストをデコードさせない。
func (b *PixelBudget) Consume(width, height int) error {
	if b == nil {
		return nil
	}
	if width < 1 || height < 1 {
		return reject("画像ファイルを読み込めませんでした。別の画像を添付してください。")
	}
	b.used += width * height
	if b.used > MaxRequestImagePixels {
		return reject("1 回に添付できる画像は合計%d万画素までです。ファイルを分けて送ってください。",
			MaxRequestImagePixels/10_000)
	}
	return nil
}

// NewIntake は directory を保存先とする Intake を作る。
// maxFileBytes が 0 以下、または MaxFileBytes を超える場合は MaxFileBytes を使う。
func NewIntake(directory string, maxFileBytes int64) *Intake {
	if maxFileBytes <= 0 || maxFileBytes > MaxFileBytes {
		maxFileBytes = MaxFileBytes
	}
	return &Intake{directory: trimDirectory(directory), maxFileBytes: maxFileBytes}
}

// Stored は受け付けた添付のメタデータ。原本は保存先へ保存済み。
type Stored struct {
	Kind       string
	Filename   string
	MIME       string
	SizeBytes  int64
	Width      *int
	Height     *int
	SHA256     string
	StorageKey string
}

// Store はアップロードを検証し、原本を保存してメタデータを返す。
//
// 拡張子・magic bytes・画像デコード・サイズ上限を検証し、拒否は *RejectedError にする。
// budget はリクエスト内の画像総画素数の予算。nil ならリクエスト合計の上限を適用しない。
func (i *Intake) Store(file *multipart.FileHeader, budget *PixelBudget) (*Stored, error) {
	if file == nil {
		return nil, reject("添付ファイルを選択してください。")
	}
	content, err := i.readUpload(file)
	if err != nil {
		return nil, err
	}
	return i.store(file.Filename, content, budget)
}

// StoreBytes はメモリ上のファイルを検証して保存する。data URL 画像の取り込みに使う。
func (i *Intake) StoreBytes(filename string, content []byte, budget *PixelBudget) (*Stored, error) {
	if len(content) == 0 {
		return nil, reject("空のファイルは添付できません。")
	}
	if int64(len(content)) > i.maxFileBytes {
		return nil, reject("ファイルサイズは%s以下にしてください。", humanBytes(i.maxFileBytes))
	}
	return i.store(filename, content, budget)
}

// store はファイル名の拡張子から種別を決め、内容を検証して保存する。
func (i *Intake) store(filename string, content []byte, budget *PixelBudget) (*Stored, error) {
	extension := strings.ToLower(strings.TrimPrefix(path.Ext(filename), "."))
	kind, ok := kindForExtension(extension)
	if !ok {
		return nil, reject("添付できるファイルはテキスト（.txt・.md・.csv）または" +
			"画像（.jpg・.jpeg・.png・.webp・.gif）です。")
	}
	mimeType := detectMimeType(content)
	if !mimeTypeMatches(extension, mimeType) {
		return nil, reject("ファイルの内容と拡張子が一致しません。拡張子を確認してから再試行してください。")
	}

	var width, height *int
	if kind == KindText {
		if err := validateText(content); err != nil {
			return nil, err
		}
	} else {
		inspectedWidth, inspectedHeight, inspectErr := inspectImage(content, extension, mimeType, budget)
		if inspectErr != nil {
			return nil, inspectErr
		}
		width, height = inspectedWidth, inspectedHeight
	}

	key, err := newStorageKey()
	if err != nil {
		return nil, err
	}
	if err := i.write(key, content); err != nil {
		return nil, err
	}
	digest := sha256.Sum256(content)
	return &Stored{
		Kind:       kind,
		Filename:   sanitizeFilename(filename, extension),
		MIME:       mimeType,
		SizeBytes:  int64(len(content)),
		Width:      width,
		Height:     height,
		SHA256:     hex.EncodeToString(digest[:]),
		StorageKey: key,
	}, nil
}

// StorageDirectory は原本の保存先ディレクトリを返す。初回は 0700 で作成する。
func (i *Intake) StorageDirectory() (string, error) {
	if i.directory == "" {
		return "", reject("添付ファイルの保存先設定が正しくありません。管理者に確認してください。")
	}
	info, err := os.Stat(i.directory)
	switch {
	case err == nil:
		if !info.IsDir() {
			return "", reject("添付ファイルの保存先設定が正しくありません。管理者に確認してください。")
		}
		return i.directory, nil
	case errors.Is(err, fs.ErrNotExist):
		if mkdirErr := os.MkdirAll(i.directory, dirPerm); mkdirErr != nil {
			return "", reject("添付ファイルの保存先を用意できませんでした。時間をおいて再試行してください。")
		}
		return i.directory, nil
	default:
		return "", reject("添付ファイルの保存先を用意できませんでした。時間をおいて再試行してください。")
	}
}

// PathFor は保存キーから原本のパスを返す。生成規則に一致しないキーは false を返す。
func (i *Intake) PathFor(storageKey string) (string, bool) {
	if !validStorageKey(storageKey) {
		return "", false
	}
	return filepath.Join(i.directory, storageKey), true
}

// DeleteFile は原本を削除する。存在しない場合は成功として扱う。
func (i *Intake) DeleteFile(storageKey string) bool {
	filePath, ok := i.PathFor(storageKey)
	if !ok {
		return false
	}
	if err := os.Remove(filePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	return true
}

// ReadText は原本を UTF-8 テキストとして読み取る（BOM は除去する）。
func (i *Intake) ReadText(storageKey string) (string, error) {
	content, err := i.ReadBinary(storageKey)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(string(content), utf8BOM), nil
}

// ReadBinary は原本をバイト列として読み取る。
func (i *Intake) ReadBinary(storageKey string) ([]byte, error) {
	filePath, ok := i.PathFor(storageKey)
	if !ok {
		return nil, reject("添付ファイルの読み込みに失敗しました。もう一度添付し直してください。")
	}
	content, err := os.ReadFile(filePath)
	if err != nil {
		return nil, reject("添付ファイルの読み込みに失敗しました。もう一度添付し直してください。")
	}
	return content, nil
}

// write は原本を保存先へ書き込む。
func (i *Intake) write(storageKey string, content []byte) error {
	directory, err := i.StorageDirectory()
	if err != nil {
		return err
	}
	if writeErr := os.WriteFile(filepath.Join(directory, storageKey), content, filePerm); writeErr != nil {
		return reject("添付ファイルを保存できませんでした。時間をおいて再試行してください。")
	}
	return nil
}

// readUpload はアップロードをサイズ上限付きで読み取る。
func (i *Intake) readUpload(file *multipart.FileHeader) (content []byte, err error) {
	reader, err := file.Open()
	if err != nil {
		return nil, reject("ファイルを読み取れませんでした。別のファイルを添付してください。")
	}
	defer func() {
		if closeErr := reader.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("アップロードのクローズに失敗しました: %w", closeErr))
		}
	}()

	content, err = io.ReadAll(io.LimitReader(reader, i.maxFileBytes+1))
	if err != nil {
		return nil, reject("ファイルを読み取れませんでした。別のファイルを添付してください。")
	}
	if len(content) == 0 {
		return nil, reject("空のファイルは添付できません。")
	}
	if int64(len(content)) > i.maxFileBytes {
		return nil, reject("ファイルサイズは%s以下にしてください。", humanBytes(i.maxFileBytes))
	}
	return content, nil
}

// kindForExtension は拡張子からテキスト・画像の別を判定する。
func kindForExtension(extension string) (string, bool) {
	if _, ok := textMimeTypes[extension]; ok {
		return KindText, true
	}
	if _, ok := imageMimeTypes[extension]; ok {
		return KindImage, true
	}
	return "", false
}

// detectMimeType は実データの MIME タイプを判定する。
func detectMimeType(content []byte) string {
	detected := http.DetectContentType(content)
	base, _, _ := strings.Cut(detected, ";")
	return strings.ToLower(strings.TrimSpace(base))
}

// mimeTypeMatches は拡張子と実データの MIME タイプが一致するかを返す。
func mimeTypeMatches(extension, mimeType string) bool {
	allowed := textMimeTypes[extension]
	if len(allowed) == 0 {
		allowed = imageMimeTypes[extension]
	}
	return slices.Contains(allowed, mimeType)
}

// validateText はテキストの UTF-8・空・文字数上限を検証する。
func validateText(content []byte) error {
	if !utf8.Valid(content) {
		return reject("UTF-8で保存されたテキストファイルを添付してください。" +
			"ExcelのCSVはUTF-8で保存し直してください。")
	}
	text := strings.TrimPrefix(string(content), utf8BOM)
	if strings.TrimSpace(text) == "" {
		return reject("ファイルの内容が空です。")
	}
	if utf8.RuneCountInString(text) > MaxTextCharacters {
		return reject("添付するテキストは%d文字以内にしてください。", MaxTextCharacters)
	}
	return nil
}

// inspectImage は画像の寸法と形式を検証し、幅・高さを返す。
func inspectImage(content []byte, extension, mimeType string, budget *PixelBudget) (*int, *int, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(content))
	if err != nil {
		return nil, nil, reject("画像ファイルを読み込めませんでした。別の画像を添付してください。")
	}
	detectedMime, known := imageFormats[format]
	if !known || detectedMime != mimeType || !slices.Contains(imageMimeTypes[extension], detectedMime) {
		return nil, nil, reject("画像の内容と拡張子が一致しません。拡張子を確認してから再試行してください。")
	}
	if config.Width < 1 || config.Height < 1 {
		return nil, nil, reject("画像ファイルを読み込めませんでした。別の画像を添付してください。")
	}
	if config.Width > MaxImageDimension || config.Height > MaxImageDimension {
		return nil, nil, reject("画像の幅・高さはそれぞれ%dピクセル以下にしてください。", MaxImageDimension)
	}
	if config.Width*config.Height > MaxImagePixels {
		return nil, nil, reject("画像の総画素数は%dピクセル以下にしてください。", MaxImagePixels)
	}
	if err := budget.Consume(config.Width, config.Height); err != nil {
		return nil, nil, err
	}

	// ヘッダーだけでは途中で切れた画素データを検出できないため、全体をデコードする。
	if err := verifyFullDecode(content, format, config); err != nil {
		return nil, nil, err
	}
	width, height := config.Width, config.Height
	return &width, &height, nil
}

// verifyFullDecode は画像全体をデコードして破損・切れ端を検出する。
//
// デコード結果は画素あたり 4 バイトを占めるため戻り値では返さず、この関数を抜けた
// 時点で参照を手放す（次のファイルのデコードと重ならず、ピークメモリが 1 枚分に収まる）。
func verifyFullDecode(content []byte, format string, config image.Config) error {
	decoded, decodedFormat, err := image.Decode(bytes.NewReader(content))
	if err != nil || decodedFormat != format {
		return reject("画像ファイルを読み込めませんでした。別の画像を添付してください。")
	}
	if bounds := decoded.Bounds(); bounds.Dx() != config.Width || bounds.Dy() != config.Height {
		return reject("画像ファイルを読み込めませんでした。別の画像を添付してください。")
	}
	return nil
}

// sanitizeFilename は表示用のファイル名を整える。
func sanitizeFilename(name, extension string) string {
	basename := path.Base(strings.ReplaceAll(name, `\`, "/"))
	basename = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7F || unicode.IsControl(r) {
			return -1
		}
		return r
	}, basename)
	basename = strings.TrimSpace(basename)
	if basename == "" || basename == "." || basename == "/" {
		basename = "attachment." + extension
	}
	if utf8.RuneCountInString(basename) > maxFilenameRunes {
		basename = string([]rune(basename)[:maxFilenameRunes])
	}
	return basename
}

// newStorageKey はランダムな保存キーを返す。
func newStorageKey() (string, error) {
	buf := make([]byte, storageKeyLength/2)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("保存キーの生成に失敗しました: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// validStorageKey は保存キーが生成規則に一致するかを返す。
func validStorageKey(storageKey string) bool {
	if len(storageKey) != storageKeyLength {
		return false
	}
	for _, r := range storageKey {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}
