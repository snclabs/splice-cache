import java.io.IOException;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.time.Duration;
import java.util.List;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * Ask SpliceCache a question from Java 17 or later. One file, no build tool
 * and no library beyond the JDK:
 *
 * <pre>
 *   java examples/java/Ask.java
 *   java examples/java/Ask.java "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?"
 *   java examples/java/Ask.java --addr 127.0.0.1:7410 --token-file secrets/reader_token "..."
 * </pre>
 *
 * Without a question it asks the three demonstration questions in order, so
 * the third one is answered entirely from results stored by the first two.
 *
 * A demo server (splicecache-server --mode demo) needs no token. In standard
 * and full mode pass --token-file with a file that holds one token.
 *
 * The JDK has no JSON parser, so this example reads the few fields it prints
 * with regular expressions. That is enough for a demonstration; an
 * application should parse replies with the JSON library it already uses.
 *
 * Exit status: 0 answered, 1 the server refused or could not be reached,
 * 2 bad arguments.
 */
public final class Ask {

    private static final List<String> DEMO_QUESTIONS = List.of(
            "서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 각각 얼마고 합계는?",
            "서울 기준 감마랑 알파를 한 대씩 100시간 돌리면 어느 쪽이 얼마나 비싸?",
            "서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?");

    private final HttpClient http = HttpClient.newBuilder()
            .connectTimeout(Duration.ofSeconds(5))
            .build();
    private final String base;
    private final String token;

    private Ask(String addr, String token) {
        this.base = "http://" + addr;
        this.token = token;
    }

    public static void main(String[] args) throws Exception {
        String addr = "127.0.0.1:7410";
        String tokenFile = null;
        String question = null;
        for (int i = 0; i < args.length; i++) {
            switch (args[i]) {
                case "--addr" -> addr = value(args, ++i, "--addr");
                case "--token-file" -> tokenFile = value(args, ++i, "--token-file");
                case "-h", "--help" -> {
                    System.out.println("usage: java Ask.java [--addr HOST:PORT] [--token-file FILE] [\"question\"]");
                    return;
                }
                default -> question = args[i];
            }
        }
        String token = tokenFile == null ? null : Files.readString(Path.of(tokenFile)).strip();
        Ask client = new Ask(addr, token);

        List<String> questions = question == null ? DEMO_QUESTIONS : List.of(question);
        for (String q : questions) {
            System.out.println("Q: " + q);
            HttpResponse<String> reply;
            try {
                reply = client.ask(q);
            } catch (IOException e) {
                System.err.println("cannot reach the server at " + addr + ": " + e);
                System.exit(1);
                return;
            }
            String body = reply.body();
            if (reply.statusCode() != 200) {
                // Errors are {"error": {"code", "message", "question", ...}}.
                System.err.println("error " + reply.statusCode() + " " + string(body, "code") + ": " + string(body, "message"));
                String clarify = string(body, "question");
                if (clarify != null) {
                    System.err.println("the server asks: " + clarify);
                }
                System.exit(1);
            }
            System.out.println(string(body, "answer"));
            System.out.printf("  request %s: cache %s, reused %s, computed %s of %s cacheable results%n",
                    string(body, "request_id"), string(body, "status"),
                    number(body, "reused"), number(body, "computed"), number(body, "eligible"));

            // The stored record of the request: one line per node of the plan.
            String trace = client.explain(string(body, "request_id")).body();
            Matcher node = Pattern.compile("\\{\"id\":\"([^\"]+)\",\"label\":\"([^\"]*)\",\"op\":\"([^\"]+)\"[^{}]*?\"action\":\"([^\"]+)\"")
                    .matcher(trace);
            while (node.find()) {
                System.out.printf("    %-4s %-16s %-18s %s%n", node.group(1), node.group(2), node.group(3), node.group(4));
            }
        }
    }

    /** POST /v1/ask with {"query": ..., "explain": false}. */
    private HttpResponse<String> ask(String query) throws IOException, InterruptedException {
        String json = "{\"query\": " + quote(query) + ", \"explain\": false}";
        return send(request("/v1/ask")
                .header("Content-Type", "application/json")
                .POST(HttpRequest.BodyPublishers.ofString(json, StandardCharsets.UTF_8)));
    }

    /** GET /v1/requests/{id}/explain: what a past request reused and computed. */
    private HttpResponse<String> explain(String requestId) throws IOException, InterruptedException {
        return send(request("/v1/requests/" + requestId + "/explain").GET());
    }

    private HttpRequest.Builder request(String path) {
        HttpRequest.Builder b = HttpRequest.newBuilder(URI.create(base + path))
                .timeout(Duration.ofSeconds(30))
                .header("Accept", "application/json");
        if (token != null) {
            b.header("Authorization", "Bearer " + token);
        }
        return b;
    }

    private HttpResponse<String> send(HttpRequest.Builder b) throws IOException, InterruptedException {
        return http.send(b.build(), HttpResponse.BodyHandlers.ofString(StandardCharsets.UTF_8));
    }

    private static String value(String[] args, int i, String option) {
        if (i >= args.length) {
            System.err.println(option + " needs a value");
            System.exit(2);
        }
        return args[i];
    }

    /** Encodes a Java string as a JSON string. */
    private static String quote(String s) {
        StringBuilder out = new StringBuilder("\"");
        for (char c : s.toCharArray()) {
            switch (c) {
                case '"' -> out.append("\\\"");
                case '\\' -> out.append("\\\\");
                case '\n' -> out.append("\\n");
                case '\r' -> out.append("\\r");
                case '\t' -> out.append("\\t");
                default -> {
                    if (c < 0x20) {
                        out.append(String.format("\\u%04x", (int) c));
                    } else {
                        out.append(c);
                    }
                }
            }
        }
        return out.append('"').toString();
    }

    /** First string value of a key, with JSON escapes decoded; null if absent. */
    private static String string(String json, String key) {
        Matcher m = Pattern.compile("\"" + Pattern.quote(key) + "\":\"((?:[^\"\\\\]|\\\\.)*)\"").matcher(json);
        if (!m.find()) {
            return null;
        }
        String raw = m.group(1);
        StringBuilder out = new StringBuilder();
        for (int i = 0; i < raw.length(); i++) {
            char c = raw.charAt(i);
            if (c != '\\' || i + 1 >= raw.length()) {
                out.append(c);
                continue;
            }
            char e = raw.charAt(++i);
            switch (e) {
                case 'n' -> out.append('\n');
                case 't' -> out.append('\t');
                case 'r' -> out.append('\r');
                case 'u' -> {
                    out.append((char) Integer.parseInt(raw.substring(i + 1, i + 5), 16));
                    i += 4;
                }
                default -> out.append(e);
            }
        }
        return out.toString();
    }

    /** First numeric value of a key; null if absent. */
    private static String number(String json, String key) {
        Matcher m = Pattern.compile("\"" + Pattern.quote(key) + "\":(-?[0-9.]+)").matcher(json);
        return m.find() ? m.group(1) : null;
    }
}
