package internal

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSplitGNUResponseFile(t *testing.T) {
	input := []byte("-Iinclude 'source dir/main.c' \"-DNAME=hello\\ world\" escaped\\ value '#literal' \"quoted\\\"value\" \"-DDOLLAR=\\$HOME\" \"-DTOOL=\\`name\\`\" '-DSINGLE=a\\ b' \"\" '' a\"\"b -I \"\"")
	want := []string{"-Iinclude", "source dir/main.c", "-DNAME=hello world", "escaped value", "#literal", `quoted"value`, "-DDOLLAR=$HOME", "-DTOOL=`name`", "-DSINGLE=a b", "", "", "ab", "-I", ""}

	got, parseErr := splitGNUResponseFile(input, maxResponseFileArguments)
	if parseErr != nil {
		t.Fatalf("parse response file failed: %v", parseErr)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("unexpected response arguments:\nwant: %#v\ngot:  %#v", want, got)
	}
}

func TestSplitGNUResponseFileRejectsNonportableInput(t *testing.T) {
	for name, test := range map[string]struct {
		input  []byte
		reason string
	}{
		"UTF-8 BOM":                     {input: []byte{0xef, 0xbb, 0xbf, 'x'}, reason: "byte order mark"},
		"UTF-16 BOM":                    {input: []byte{0xff, 0xfe, 'x', 0}, reason: "byte order mark"},
		"NUL":                           {input: []byte{'a', 0, 'b'}, reason: "NUL byte"},
		"invalid UTF-8":                 {input: []byte{0xff}, reason: "invalid UTF-8"},
		"trailing escape":               {input: []byte(`value\`), reason: "trailing escape"},
		"escaped newline":               {input: []byte("value\\\nnext"), reason: "escaped newline"},
		"single quoted trailing escape": {input: []byte("'value\\"), reason: "trailing escape"},
		"double quoted trailing escape": {input: []byte("\"value\\"), reason: "trailing escape"},
		"unterminated quote":            {input: []byte(`'value`), reason: "unterminated quote"},
	} {
		t.Run(name, func(t *testing.T) {
			arguments, parseErr := splitGNUResponseFile(test.input, maxResponseFileArguments)
			if parseErr == nil || !strings.Contains(parseErr.reason, test.reason) {
				t.Fatalf("expected %q error, got arguments=%#v error=%#v", test.reason, arguments, parseErr)
			}
			if parseErr.offset < 0 {
				t.Fatalf("response parse error lacks byte offset: %#v", parseErr)
			}
		})
	}
}

func TestExpandCompilerResponseFilesRecursively(t *testing.T) {
	workingDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workingDir, "outer.rsp"), []byte(`"first value" @@nested.rsp -c src/main.c`), 0o644); err != nil {
		t.Fatalf("write outer response file failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workingDir, "@nested.rsp"), []byte(`-DVALUE=one\ two -Iinclude`), 0o644); err != nil {
		t.Fatalf("write nested response file failed: %v", err)
	}

	tool := newTestTool(t, Config{})
	arguments := []string{"ccache", "gcc", "@outer.rsp"}
	got, err := tool.expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), workingDir)
	if err != nil {
		t.Fatalf("expand response files failed: %v", err)
	}
	want := []string{"ccache", "gcc", "first value", "-DVALUE=one two", "-Iinclude", "-c", "src/main.c"}
	if !slices.Equal(got, want) {
		t.Fatalf("unexpected expanded arguments:\nwant: %#v\ngot:  %#v", want, got)
	}
}

func TestExpandCompilerResponseFilesUsesCompilerWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	workingDir := filepath.Join(root, "build")
	if err := os.Mkdir(workingDir, 0o755); err != nil {
		t.Fatalf("create compiler working directory failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workingDir, "outer.rsp"), []byte(`@nested.rsp`), 0o644); err != nil {
		t.Fatalf("write outer response file failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workingDir, "nested.rsp"), []byte(`-c main.c`), 0o644); err != nil {
		t.Fatalf("write nested response file failed: %v", err)
	}

	tool := newTestTool(t, Config{})
	arguments := []string{"gcc", "@outer.rsp"}
	got, err := tool.expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), workingDir)
	if err != nil {
		t.Fatalf("expand response files failed: %v", err)
	}
	if want := []string{"gcc", "-c", "main.c"}; !slices.Equal(got, want) {
		t.Fatalf("nested response path did not use compiler cwd: want %v, got %v", want, got)
	}
}

func TestExpandCompilerResponseFilesResolvesSymlinkBeforeParent(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("requires Unix path resolution")
	}
	root := t.TempDir()
	target := filepath.Join(root, "build", "debug")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "out")); err != nil {
		t.Skipf("symlink is unavailable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "args.rsp"), []byte("-DWRONG -c wrong.c"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "build", "args.rsp"), []byte("-DRIGHT -c main.c"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newTestTool(t, Config{})
	for _, filename := range []string{"out/../args.rsp", root + "/out/../args.rsp"} {
		arguments := []string{"gcc", "@" + filename}
		got, err := tool.expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), root)
		if err != nil || !slices.Equal(got, []string{"gcc", "-DRIGHT", "-c", "main.c"}) {
			t.Fatalf("expand %q: got %v, error %v", filename, got, err)
		}
	}
}

func TestExpandCompilerResponseFilesRejectsInvalidFiles(t *testing.T) {
	for name, setup := range map[string]func(*testing.T, string){
		"missing": func(_ *testing.T, _ string) {},
		"directory": func(t *testing.T, workingDir string) {
			if err := os.Mkdir(filepath.Join(workingDir, "arguments.rsp"), 0o755); err != nil {
				t.Fatalf("create response directory failed: %v", err)
			}
		},
		"cycle": func(t *testing.T, workingDir string) {
			if err := os.WriteFile(filepath.Join(workingDir, "arguments.rsp"), []byte("@arguments.rsp"), 0o644); err != nil {
				t.Fatalf("write cyclic response file failed: %v", err)
			}
		},
		"malformed": func(t *testing.T, workingDir string) {
			if err := os.WriteFile(filepath.Join(workingDir, "arguments.rsp"), []byte("-DSECRET=value 'unterminated"), 0o644); err != nil {
				t.Fatalf("write malformed response file failed: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			workingDir := t.TempDir()
			setup(t, workingDir)
			tool := newTestTool(t, Config{})
			arguments := []string{"gcc", "@arguments.rsp", "-c", "outside.c"}
			expanded, err := tool.expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), workingDir)
			if err == nil || expanded != nil {
				t.Fatalf("invalid response file was partially expanded: arguments=%#v error=%v", expanded, err)
			}
			if name == "malformed" && (strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), "at byte")) {
				t.Fatalf("malformed response diagnostic leaked contents or lacked offset: %v", err)
			}
		})
	}
}

func TestExpandCompilerResponseFilesEnforcesLimits(t *testing.T) {
	t.Run("depth", func(t *testing.T) {
		workingDir := t.TempDir()
		for index := range maxResponseFileDepth {
			contents := "x"
			if index+1 < maxResponseFileDepth {
				contents = "@" + responseTestFilename(index+1)
			}
			if err := os.WriteFile(filepath.Join(workingDir, responseTestFilename(index)), []byte(contents), 0o644); err != nil {
				t.Fatalf("write response file %d failed: %v", index, err)
			}
		}
		arguments := []string{"gcc", "@" + responseTestFilename(0)}
		expanded, err := newTestTool(t, Config{}).expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), workingDir)
		if err != nil || !slices.Equal(expanded, []string{"gcc", "x"}) {
			t.Fatalf("depth limit rejected exact recursive boundary: arguments=%#v error=%v", expanded, err)
		}
		if err := os.WriteFile(filepath.Join(workingDir, responseTestFilename(maxResponseFileDepth-1)), []byte("@unopened.rsp"), 0o644); err != nil {
			t.Fatalf("write over-limit response file failed: %v", err)
		}
		assertResponseExpansionError(t, workingDir, "@"+responseTestFilename(0), "depth limit")
	})

	t.Run("file size", func(t *testing.T) {
		workingDir := t.TempDir()
		data := make([]byte, maxResponseFileSize+1)
		for i := range data {
			data[i] = 'x'
		}
		if err := os.WriteFile(filepath.Join(workingDir, "large.rsp"), data, 0o644); err != nil {
			t.Fatalf("write large response file failed: %v", err)
		}
		assertResponseExpansionError(t, workingDir, "@large.rsp", "size limit")
	})

	t.Run("argument count", func(t *testing.T) {
		workingDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workingDir, "many.rsp"), []byte(strings.Repeat("x ", maxResponseFileArguments+1)), 0o644); err != nil {
			t.Fatalf("write response file failed: %v", err)
		}
		assertResponseExpansionError(t, workingDir, "@many.rsp", "argument limit")
	})

	t.Run("nested argument count", func(t *testing.T) {
		workingDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workingDir, "outer.rsp"), []byte("first @nested.rsp"), 0o644); err != nil {
			t.Fatalf("write outer response file failed: %v", err)
		}
		if err := os.WriteFile(filepath.Join(workingDir, "nested.rsp"), []byte(strings.Repeat("x ", maxResponseFileArguments-1)), 0o644); err != nil {
			t.Fatalf("write nested response file failed: %v", err)
		}
		assertResponseExpansionError(t, workingDir, "@outer.rsp", "argument limit")
	})
}

func responseTestFilename(index int) string {
	return "depth-" + string(rune('a'+index)) + ".rsp"
}

func assertResponseExpansionError(t *testing.T, workingDir, responseArgument, reason string) {
	t.Helper()
	tool := newTestTool(t, Config{})
	arguments := []string{"gcc", responseArgument}
	result, err := tool.expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), workingDir)
	if err == nil || !strings.Contains(err.Error(), reason) || result != nil {
		t.Fatalf("expected %q expansion failure, got arguments=%#v error=%v", reason, result, err)
	}
}

func TestExpandCompilerResponseFilesHonorsContextCancellation(t *testing.T) {
	workingDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workingDir, "arguments.rsp"), []byte("-c main.c"), 0o644); err != nil {
		t.Fatalf("write response file failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tool := newTestTool(t, Config{})
	tool.Context = ctx
	arguments := []string{"gcc", "@arguments.rsp"}
	if result, err := tool.expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), workingDir); err == nil || result != nil {
		t.Fatalf("canceled expansion succeeded: arguments=%#v error=%v", result, err)
	}
}

func TestResponseFileCompilerModes(t *testing.T) {
	for name, test := range map[string]struct {
		arguments []string
		want      bool
	}{
		"GCC":                   {arguments: []string{"gcc", "@args.rsp"}, want: true},
		"MinGW GCC":             {arguments: []string{"x86_64-w64-mingw32-g++", "@args.rsp"}, want: true},
		"Clang GNU":             {arguments: []string{"clang", "@args.rsp"}, want: true},
		"Clang POSIX quoting":   {arguments: []string{"clang", "--rsp-quoting=posix", "@args.rsp"}, want: true},
		"clang-cl":              {arguments: []string{"clang-cl", "@args.rsp"}},
		"Clang CL mode":         {arguments: []string{"clang", "--driver-mode=cl", "@args.rsp"}},
		"Clang Windows quoting": {arguments: []string{"clang", "--rsp-quoting=windows", "@args.rsp"}},
		"custom compiler":       {arguments: []string{"mycc", "@args.rsp"}},
	} {
		t.Run(name, func(t *testing.T) {
			invocation := parseCompilerInvocation(test.arguments)
			if got := supportsGNUResponseFiles(test.arguments, invocation); got != test.want {
				t.Fatalf("unexpected GNU response support: want %t, got %t", test.want, got)
			}
		})
	}
}

func TestExpandCompilerResponseFilesRejectsCLModeFromResponseFile(t *testing.T) {
	workingDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workingDir, "arguments.rsp"), []byte("--driver-mode=cl -c main.c"), 0o644); err != nil {
		t.Fatalf("write response file failed: %v", err)
	}
	tool := newTestTool(t, Config{})
	arguments := []string{"clang", "@arguments.rsp"}
	result, err := tool.expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), workingDir)
	if err == nil || !strings.Contains(err.Error(), "CL driver mode") || result != nil {
		t.Fatalf("CL mode from response file was accepted: arguments=%#v error=%v", result, err)
	}
}

func TestExpandCompilerResponseFilesUsesOuterResponseQuoting(t *testing.T) {
	workingDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workingDir, "arguments.rsp"), []byte("--rsp-quoting=windows -c main.c"), 0o644); err != nil {
		t.Fatalf("write response file failed: %v", err)
	}
	tool := newTestTool(t, Config{})

	t.Run("final outer POSIX", func(t *testing.T) {
		arguments := []string{"clang", "--rsp-quoting=windows", "--rsp-quoting=posix", "@arguments.rsp"}
		result, err := tool.expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), workingDir)
		if err != nil {
			t.Fatalf("final outer POSIX response quoting was rejected: %v", err)
		}
		want := []string{"clang", "--rsp-quoting=windows", "--rsp-quoting=posix", "--rsp-quoting=windows", "-c", "main.c"}
		if !slices.Equal(result, want) {
			t.Fatalf("unexpected expanded arguments:\nwant: %#v\ngot:  %#v", want, result)
		}
	})

	t.Run("final outer Windows", func(t *testing.T) {
		arguments := []string{"clang", "--rsp-quoting=posix", "--rsp-quoting=windows", "@arguments.rsp"}
		result, err := tool.expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), workingDir)
		if err != nil {
			t.Fatalf("opaque Windows response quoting returned an error: %v", err)
		}
		if !slices.Equal(result, arguments) {
			t.Fatalf("Windows-quoted response file was expanded:\nwant: %#v\ngot:  %#v", arguments, result)
		}
	})

	t.Run("response contents do not change tokenizer", func(t *testing.T) {
		arguments := []string{"clang", "--rsp-quoting=posix", "@arguments.rsp"}
		result, err := tool.expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), workingDir)
		if err != nil {
			t.Fatalf("response-file option changed the outer tokenizer: %v", err)
		}
		want := []string{"clang", "--rsp-quoting=posix", "--rsp-quoting=windows", "-c", "main.c"}
		if !slices.Equal(result, want) {
			t.Fatalf("unexpected expanded arguments:\nwant: %#v\ngot:  %#v", want, result)
		}
	})
}

func TestExpandCompilerResponseFilesEnforcesFileAndAggregateBoundaries(t *testing.T) {
	workingDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workingDir, "one-byte.rsp"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write file-count boundary response file failed: %v", err)
	}
	expansion := responseFileExpansion{
		tool:       newTestTool(t, Config{}),
		workingDir: workingDir,
		fileCount:  maxResponseFiles - 1,
	}
	result := []string{"gcc"}
	if err := expansion.expandFile(&result, "one-byte.rsp", 1); err != nil || !slices.Equal(result, []string{"gcc", "x"}) {
		t.Fatalf("file limit rejected exact boundary: arguments=%#v error=%v", result, err)
	}
	if expansion.fileCount != maxResponseFiles {
		t.Fatalf("successful expansion did not consume file budget: %d", expansion.fileCount)
	}
	if err := expansion.expandFile(&result, "one-byte.rsp", 1); err == nil || !strings.Contains(err.Error(), "file limit") {
		t.Fatalf("file limit accepted one extra file: error=%v", err)
	}
	for _, total := range []int64{maxResponseFileBytes - 1, maxResponseFileBytes} {
		t.Run(fmt.Sprintf("aggregate bytes %d", total), func(t *testing.T) {
			expansion := responseFileExpansion{
				tool:       newTestTool(t, Config{}),
				workingDir: workingDir,
				totalBytes: total,
			}
			result := []string{"gcc"}
			err := expansion.expandFile(&result, "one-byte.rsp", 1)
			if total == maxResponseFileBytes-1 {
				if err != nil || !slices.Equal(result, []string{"gcc", "x"}) {
					t.Fatalf("aggregate limit rejected exact boundary: arguments=%#v error=%v", result, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "total size limit") {
				t.Fatalf("aggregate limit accepted one extra byte: error=%v", err)
			}
		})
	}

	for _, output := range []int64{maxResponseFileOutput - 2, maxResponseFileOutput - 1} {
		t.Run(fmt.Sprintf("output bytes %d", output), func(t *testing.T) {
			expansion := responseFileExpansion{outputBytes: output}
			result := []string{}
			err := expansion.appendArgument(&result, "x", "")
			if output == maxResponseFileOutput-2 {
				if err != nil || !slices.Equal(result, []string{"x"}) {
					t.Fatalf("output limit rejected exact boundary: arguments=%#v error=%v", result, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "output limit") {
				t.Fatalf("output limit accepted one extra byte: error=%v", err)
			}
		})
	}
}

func TestResponseExpansionCountsPriorArguments(t *testing.T) {
	workingDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workingDir, "one.rsp"), []byte("-DONE=1"), 0o644); err != nil {
		t.Fatalf("write response file failed: %v", err)
	}
	for _, count := range []int{maxResponseFileArguments - 1, maxResponseFileArguments} {
		t.Run(fmt.Sprintf("prior arguments %d", count), func(t *testing.T) {
			arguments := make([]string, count+1)
			arguments[0] = "gcc"
			for index := 1; index < count; index++ {
				arguments[index] = "-DPRIOR=1"
			}
			arguments[count] = "@one.rsp"
			expanded, err := newTestTool(t, Config{}).expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), workingDir)
			if count == maxResponseFileArguments-1 {
				if err != nil || len(expanded) != maxResponseFileArguments || expanded[len(expanded)-1] != "-DONE=1" {
					t.Fatalf("prior argv budget rejected exact boundary: count=%d error=%v", len(expanded), err)
				}
				return
			}
			if err == nil || expanded != nil || !strings.Contains(err.Error(), "argument limit") {
				t.Fatalf("prior argv budget accepted response argument: count=%d error=%v", len(expanded), err)
			}
		})
	}
}

func TestExpandCompilerResponseFilesDetectsFileIdentityRecursion(t *testing.T) {
	for name, link := range map[string]func(string, string) error{
		"hardlink": os.Link,
		"symlink":  os.Symlink,
	} {
		t.Run(name, func(t *testing.T) {
			workingDir := t.TempDir()
			original := filepath.Join(workingDir, "original.rsp")
			contents := strings.Repeat("x ", maxResponseFileArguments/2+1) + "@alias.rsp"
			if err := os.WriteFile(original, []byte(contents), 0o644); err != nil {
				t.Fatalf("write response file failed: %v", err)
			}
			alias := filepath.Join(workingDir, "alias.rsp")
			if err := link(original, alias); err != nil {
				t.Skipf("%s is unavailable: %v", name, err)
			}
			arguments := []string{"gcc", "@original.rsp"}
			expanded, err := newTestTool(t, Config{}).expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), workingDir)
			if err == nil || expanded != nil || !strings.Contains(err.Error(), "recursive expansion") {
				t.Fatalf("%s identity recursion was not rejected: arguments=%#v error=%v", name, expanded, err)
			}
		})
	}
}

func TestExpandCompilerResponseFilesPreservesUTF8(t *testing.T) {
	workingDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workingDir, "arguments.rsp"), []byte("-D名称=值 -c 源码.c"), 0o644); err != nil {
		t.Fatalf("write UTF-8 response file failed: %v", err)
	}
	arguments := []string{"gcc", "@arguments.rsp"}
	expanded, err := newTestTool(t, Config{}).expandCompilerResponseFiles(arguments, parseCompilerInvocation(arguments), workingDir)
	if err != nil || !slices.Equal(expanded, []string{"gcc", "-D名称=值", "-c", "源码.c"}) {
		t.Fatalf("UTF-8 response expansion changed bytes: arguments=%#v error=%v", expanded, err)
	}
}
