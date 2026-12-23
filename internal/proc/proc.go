// Package proc は子プロセスのプロセスグループ（Windows ではジョブオブジェクト）を扱う。
//
// Unix は Setpgid でプロセスグループを分け、負の PID へ SIGKILL を送る。
// Windows はプロセスグループが無いため、Start で子をジョブオブジェクトへ登録し、
// 所属する全プロセスを止める。ジョブを使えない環境では、Toolhelp スナップショットで
// 親子関係をたどる方式へフォールバックする。
package proc
