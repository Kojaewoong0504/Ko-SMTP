package main

import (
	"bufio"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"time"
)

// 서버 도메인 이름 상수
// EHLO/HELO 응답, 220 인사말 등에서 서버를 식별하는 데 사용된다
// 실제 운영 환경에서는 실제 도메인명으로 변경해야 한다 (예: mail.example.com)
const serverName = "localhost"

const (
	StateGreeting = iota
	StateReady
	StateMail
	StateRcpt
	StateData
)

const (
	MaxCommandLine = 512
	MaxMessageSize = 64 * 1024
)

func main() {
	// TCP 소켓을 2525번 포트에 바인딩하여 수신 대기
	// 표준 SMTP 포트는 25번이지만 개발 환경에서는 ISP 차단 우려로 2525 사용
	os.MkdirAll("mails", 0755)
	listener, err := net.Listen("tcp", ":2525")
	if err != nil {
		log.Fatal(err)
	}
	// 함수 종료 시 리스너 자원 반환 (defer는 함수가 끝날 때 실행됨)
	defer listener.Close()

	log.Println("SMTP Server Started on port 2525")

	for {
		// 클라이언트 연결 요청을 수락
		// Accept()는 연결이 올 때까지 블로킹 상태로 대기한다
		conn, err := listener.Accept()
		if err != nil {
			log.Println("accept:", err)
			continue
		}
		// 새 연결마다 goroutine을 생성하여 동시에 여러 클라이언트를 처리
		// go 키워드가 없으면 한 번에 하나의 연결만 처리 가능
		go handleConn(conn)
	}
}

func handleConn(conn net.Conn) {
	// 함수 종료 시 TCP 연결 자원 반환
	defer conn.Close()

	// bufio.Reader: TCP 스트림을 줄 단위로 읽기 위한 버퍼
	// 네트워크 데이터는 바이트 스트림이므로 \n 기준으로 잘라 읽어야 한다
	reader := bufio.NewReader(conn)

	// bufio.Writer: 응답을 버퍼에 모았다가 Flush() 시점에 한 번에 전송
	// 매번 즉시 전송하는 것보다 네트워크 효율이 좋다
	writer := bufio.NewWriter(conn)

	// writeLine: 응답 전송을 위한 헬퍼 함수
	// RFC 5321에서 모든 줄은 반드시 \r\n(CRLF)으로 끝나야 한다
	// \n(LF)만 사용하면 일부 클라이언트에서 파싱 오류가 발생할 수 있다
	writeLine := func(line string) error {
		if _, err := fmt.Fprintf(writer, "%s\r\n", line); err != nil {
			return err
		}
		// Flush()를 호출해야 버퍼에 쌓인 데이터가 실제로 전송된다
		return writer.Flush()
	}

	state := StateGreeting
	from := ""
	rcpt := []string{}
	message := ""

	resetSession := func(keepState bool) {
		if !keepState {
			state = StateReady
		}
		from = ""
		rcpt = []string{}
		message = ""
	}
	// 1. 클라이언트 IP
	clientIP := conn.RemoteAddr().String()
	ehloArg := "" // EHLO에서 받은 클라이언트 도메인 저장
	// RFC 5321 Section 3.1: 연결이 수립되면 서버가 먼저 220을 보내야 한다
	// 형식: 220 <도메인> <설명>
	if err := writeLine("220 " + serverName + " Simple Mail Transfer Service Ready"); err != nil {
		return
	}
	// 클라이언트가 QUIT을 보내거나 연결이 끊길 때까지 명령을 반복 처리
	for {
		conn.SetDeadline(time.Now().Add(5 * time.Minute))
		// \n이 나올 때까지 한 줄을 읽는다
		// TCP는 스트림 기반이라 한 번에 전체 명령이 오지 않을 수 있어 ReadString 사용
		line, err := reader.ReadString('\n')
		if err != nil {
			// 클라이언트가 연결을 끊었거나 네트워크 오류 발생
			log.Println("connection closed", err)
			return
		}
		if len(line) > MaxCommandLine {
			writeLine("500 Command line too long")
			continue
		}
		// \r\n 또는 \n 제거하여 순수 명령 문자열만 남긴다
		line = strings.TrimRight(line, "\r\n")

		// 수신한 명령을 서버 로그에 기록
		// TODO: log.Println → log.Printf 로 수정 필요 (%s 포맷 지원)
		log.Printf("C: %s", line)

		// 빈 줄 수신 시 오류 응답
		// RFC 5321에서 명령은 반드시 동사로 시작해야 한다
		if line == "" {
			if err := writeLine("500 Empty comamnd"); err != nil {
				return
			}
			continue
		}

		// 명령어(cmd)와 인수(arg)를 첫 번째 공백 기준으로 분리
		// strings.Cut은 구분자가 없으면 전체를 cmd에, arg는 빈 문자열로 반환
		// 예) "EHLO test.com" → cmd="EHLO", arg="test.com"
		// 예) "QUIT"         → cmd="QUIT",  arg=""
		cmd, arg, _ := strings.Cut(line, " ")

		// RFC 5321 Section 2.4: 명령어는 대소문자 구분 없이 처리해야 한다 (MUST)
		// ehlo, Ehlo, EHLO 모두 동일하게 처리하기 위해 대문자로 통일
		cmd = strings.ToUpper(cmd)

		// 인수 앞뒤 공백 제거
		arg = strings.TrimSpace(arg)

		switch cmd {
		case "EHLO":
			// RFC 5321 Section 4.1.1.1
			// EHLO는 클라이언트가 서버에 신원을 알리고 확장 기능을 협상하는 명령
			// 인수(도메인 또는 주소 리터럴)가 없으면 501 반환
			if arg == "" {
				if err := writeLine("501 Syntax: EHLO hostname"); err != nil {
					return
				}
				continue
			}

			resetSession(false)
			ehloArg = arg
			// 다중 응답 형식: 마지막 줄 제외는 "250-", 마지막 줄은 "250 "
			// 클라이언트는 하이픈을 보면 다음 줄을 계속 읽고, 공백을 보면 응답 끝으로 판단
			if err := writeLine("250-" + serverName + " greets " + arg); err != nil {
				return
			}
			// 현재는 HELP만 지원 목록에 포함
			// Phase 3에서 8BITMIME, SIZE, STARTTLS 등을 여기에 추가하게 된다
			if err := writeLine("250 HELP"); err != nil {
				return
			}

		case "HELO":
			// RFC 5321 Section 4.1.1.1
			// HELO는 확장 기능을 지원하지 않는 구형 클라이언트용 명령
			// EHLO와 달리 지원 기능 목록을 응답하지 않는다
			if arg == "" {
				if err := writeLine("501 Syntax: HELO hostname"); err != nil {
					return
				}
				continue
			}

			resetSession(false)

			// HELO 응답은 단순히 서버 도메인만 포함
			if err := writeLine("250 " + serverName); err != nil {
				return
			}
		case "MAIL":
			if state != StateReady {
				if err := writeLine("503 Bad sequence of commands"); err != nil {
					return
				}
				continue
			}
			resetSession(true)
			parts := strings.SplitN(arg, ":", 2)
			if len(parts) != 2 {
				// 501 반환
				if err := writeLine("501 Syntax: MAIL FROM:<address>"); err != nil {
					return
				}
				continue
			}
			mailCmd := parts[0]
			from = parts[1]
			if strings.ToUpper(mailCmd) != "FROM" || from == "" {
				if err := writeLine("501 Syntax: MAIL FROM:<address>"); err != nil {
					return
				}
				continue
			}
			state = StateMail

			if err := writeLine("250 OK"); err != nil {
				return
			}
		case "RCPT":
			if state != StateMail && state != StateRcpt {
				if err := writeLine("503 Bad sequence of commands"); err != nil {
					return
				}
				continue
			}
			parts := strings.SplitN(arg, ":", 2)
			if len(parts) != 2 {
				if err := writeLine("501 Syntax: RCPT TO:<address>"); err != nil {
					return
				}
				continue
			}
			rcptCmd := parts[0]
			rcptArg := parts[1]
			if strings.ToUpper(rcptCmd) != "TO" || rcptArg == "" {
				if err := writeLine("501 Syntax: RCPT TO:<address>"); err != nil {
					return
				}
				continue
			}
			if len(rcpt) >= 100 {
				if err := writeLine("452 Error: exceeded max recipients"); err != nil {
					return
				}
				continue
			}
			rcpt = append(rcpt, rcptArg)
			state = StateRcpt
			if err := writeLine("250 OK"); err != nil {
				return
			}
		case "DATA":
			if state != StateRcpt {
				if err := writeLine("503 Bad sequence of commands"); err != nil {
					return
				}
				continue
			}
			if err := writeLine("354 Start mail input; end with <CRLF>.<CRLF>"); err != nil {
				return
			}
			// 메시지 수신 루프
			// 250 OK를 받으면 메일 데이터 전송 모드로 전환됨
			// 메일 데이터는 "." 하나만 있는 줄을 만날 때까지 읽는다
			msgLines := []string{}
			conn.SetDeadline(time.Now().Add(3 * time.Minute))
			totalSize := 0
			for {
				// 한 줄씩 읽는다
				line, err := reader.ReadString('\n')
				if err != nil {
					log.Println("error reading data", err)
					if err := writeLine("554 Error on DATA read"); err != nil {
						return
					}
					return
				}
				totalSize += len(line)
				if totalSize > MaxMessageSize {
					if err := writeLine("552 Message size exceeds fixed maximun message size"); err != nil {
						return
					}
					return
				}
				line = strings.TrimRight(line, "\r\n")

				if line == "." {
					break
				}
				line = strings.TrimPrefix(line, ".")
				msgLines = append(msgLines, line)
				// 현재는 단순히 로그에 기록
				log.Printf("DATA: %s", line)

			}
			message = strings.Join(msgLines, "\n")
			mailFileName := fmt.Sprintf("%d.eml", time.Now().UnixNano())
			receivedCount := strings.Count(message, "Received:")
			if receivedCount >= 100 {
				if err := writeLine("554 Too many hops"); err != nil {
					return
				}
				return
			}
			received := fmt.Sprintf(
				"Received: from %s (%s)\r\n\tby %s\r\n\twith ESMTP\r\n\t; %s",
				ehloArg,
				clientIP,
				serverName,
				time.Now().Format("Mon, 02 Jan 2006 15:04:05 -0700"),
			)
			message = received + "\r\n" + message

			conn.SetDeadline(time.Now().Add(10 * time.Minute))
			err := os.WriteFile("mails/"+mailFileName, []byte(message), 0666)
			if err != nil {
				log.Println("error writing mail file", err)
				if err := writeLine("554 Error on DATA write"); err != nil {
					return
				}
				return
			}
			resetSession(false)
			if err := writeLine("250 OK"); err != nil {
				return
			}
		case "HELP":
			// RFC 5321 Section 4.1.1.8
			// 서버가 지원하는 명령 목록을 사람이 읽을 수 있는 형태로 반환
			// 214는 Help message 응답 코드
			if err := writeLine("214 Commands supported: EHLO HELO HELP QUIT"); err != nil {
				return
			}
		case "RSET":
			resetSession(true)
			if err := writeLine("250 OK"); err != nil {
				return
			}

		case "NOOP":

			if err := writeLine("250 OK"); err != nil {
				return
			}
		case "VRFY":
			if err := writeLine("252 Cannot VRFY user, but will accept message and attempt delivery"); err != nil {
				return
			}
		case "QUIT":
			// RFC 5321 Section 4.1.1.10
			// 221 응답 후 연결 종료
			// 221을 보내기 전에 연결을 먼저 닫으면 안 된다 (MUST NOT)
			_ = writeLine("221 " + serverName + " Bye")
			return // defer conn.Close()가 실행되어 연결이 닫힌다

		default:
			// RFC 5321: 알 수 없는 명령에 대해 500 반환 후 연결 유지
			// 모르는 명령을 받았다고 연결을 끊으면 RFC 위반이다
			if err := writeLine("500 Command unrecognized"); err != nil {
				return
			}
		}
	}
}
