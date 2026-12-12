package config

import (
	"slices"
	"testing"
)

func TestParseDotenvReadsKeysValuesAndWhereTheyAre(t *testing.T) {
	content := "# App\n" +
		"APP_NAME=Laravel\n" +
		"\n" +
		"export APP_ENV=local\n" +
		"  APP_DEBUG = true # inline comment\n" +
		"APP_URL=http://localhost#not-a-comment\n" +
		"EMPTY=\n" +
		"SINGLE='literal \\n \\\\'\n" +
		"DOUBLE=\"tab\\there \\\"quoted\\\"\"\r\n" +
		"not an assignment\n" +
		"export\n" +
		"BAD-KEY=x\n" +
		"LAST=1"
	want := []DotenvEntry{
		{Key: "APP_NAME", Value: "Laravel", Line: 1, Column: 0},
		{Key: "APP_ENV", Value: "local", Line: 3, Column: 7},
		{Key: "APP_DEBUG", Value: "true", Line: 4, Column: 2},
		{Key: "APP_URL", Value: "http://localhost#not-a-comment", Line: 5, Column: 0},
		{Key: "EMPTY", Value: "", Line: 6, Column: 0},
		{Key: "SINGLE", Value: `literal \n \\`, Line: 7, Column: 0},
		{Key: "DOUBLE", Value: "tab\there \"quoted\"", Line: 8, Column: 0},
		{Key: "LAST", Value: "1", Line: 12, Column: 0},
	}
	if got := ParseDotenv(content); !slices.Equal(got, want) {
		t.Errorf("ParseDotenv =\n%+v\nwant\n%+v", got, want)
	}
}

func TestParseDotenvSkipsTheLinesOfAQuotedValue(t *testing.T) {
	content := "PRIVATE_KEY=\"-----BEGIN KEY-----\n" +
		"NOT_A_KEY=inside the value\n" +
		"# nor a comment\n" +
		"-----END KEY-----\"\n" +
		"SINGLE='one\n" +
		"ALSO_INSIDE=1\n" +
		"'\n" +
		"AFTER=yes\n"
	var keys []string
	for _, entry := range ParseDotenv(content) {
		keys = append(keys, entry.Key)
	}
	if want := []string{"PRIVATE_KEY", "SINGLE", "AFTER"}; !slices.Equal(keys, want) {
		t.Errorf("keys = %v, want %v", keys, want)
	}
}

func TestParseDotenvUnterminatedQuoteTakesTheRestOfTheFile(t *testing.T) {
	entries := ParseDotenv("OPEN=\"never closed\nHIDDEN=1\n")
	if len(entries) != 1 || entries[0].Key != "OPEN" {
		t.Errorf("an unterminated value hides no keys after it, as phpdotenv fails on it: %+v", entries)
	}
}

func TestParseDotenvDecodesDoubleQuotedEscapesAndAnEmptyLastValue(t *testing.T) {
	entries := ParseDotenv("ESCAPED=\"a\\nb\\rc\\fd\\ve\\$f\\xg\"\nSINGLE='a\\nb'\nLAST=")
	want := []DotenvEntry{
		{Key: "ESCAPED", Value: "a\nb\rc\fd\ve$f\\xg", Line: 0, Column: 0},
		{Key: "SINGLE", Value: "a\\nb", Line: 1, Column: 0},
		{Key: "LAST", Value: "", Line: 2, Column: 0},
	}
	if !slices.Equal(entries, want) {
		t.Errorf("ParseDotenv =\n%+v\nwant\n%+v", entries, want)
	}
}

func TestParseDotenvTakesSingleQuotedValuesLiterally(t *testing.T) {
	content := "BACKUP_DIR='C:\\backups\\'\n" +
		"APP_KEY=base64:key\n" +
		"DB_HOST=db\n"
	want := []DotenvEntry{
		{Key: "BACKUP_DIR", Value: `C:\backups\`, Line: 0, Column: 0},
		{Key: "APP_KEY", Value: "base64:key", Line: 1, Column: 0},
		{Key: "DB_HOST", Value: "db", Line: 2, Column: 0},
	}
	if got := ParseDotenv(content); !slices.Equal(got, want) {
		t.Errorf("a backslash before a single quote doesn't escape it:\n%+v\nwant\n%+v", got, want)
	}
}

func TestParseDotenvSkipsAByteOrderMark(t *testing.T) {
	got := ParseDotenv("\uFEFFAPP_NAME=Laravel\nAPP_ENV=local\n")
	want := []DotenvEntry{
		{Key: "APP_NAME", Value: "Laravel", Line: 0, Column: 0},
		{Key: "APP_ENV", Value: "local", Line: 1, Column: 0},
	}
	if !slices.Equal(got, want) {
		t.Errorf("ParseDotenv =\n%+v\nwant\n%+v", got, want)
	}
}

func TestParseDotenvReadsQuotedKeys(t *testing.T) {
	content := "\"DOUBLE\"=1\n" +
		"'SINGLE'=2\n" +
		"export \"EXPORTED\"=3\n" +
		"\"MISMATCHED'=4\n" +
		"\"\"=5\n"
	want := []DotenvEntry{
		{Key: "DOUBLE", Value: "1", Line: 0, Column: 1},
		{Key: "SINGLE", Value: "2", Line: 1, Column: 1},
		{Key: "EXPORTED", Value: "3", Line: 2, Column: 8},
	}
	if got := ParseDotenv(content); !slices.Equal(got, want) {
		t.Errorf("ParseDotenv =\n%+v\nwant\n%+v", got, want)
	}
}

func TestParseDotenvInterpolatesKeysAssignedEarlier(t *testing.T) {
	content := "APP_URL=http://localhost\n" +
		"ASSET_URL=${APP_URL}/assets\n" +
		"MAIL_FROM=\"noreply@${APP_URL}\"\n" +
		"ESCAPED=\"\\${APP_URL}\"\n" +
		"LITERAL='${APP_URL}'\n" +
		"MISSING=${NOT_SET}\n" +
		"LATER=${DEFINED_BELOW}\n" +
		"UNCLOSED=${APP_URL\n" +
		"DEFINED_BELOW=x\n"
	want := map[string]string{
		"ASSET_URL": "http://localhost/assets",
		"MAIL_FROM": "noreply@http://localhost",
		"ESCAPED":   "${APP_URL}",
		"LITERAL":   "${APP_URL}",
		"MISSING":   "${NOT_SET}",
		"LATER":     "${DEFINED_BELOW}",
		"UNCLOSED":  "${APP_URL",
	}
	got := map[string]string{}
	for _, entry := range ParseDotenv(content) {
		got[entry.Key] = entry.Value
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %q, want %q", key, got[key], value)
		}
	}
}
