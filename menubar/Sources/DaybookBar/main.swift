// Daybook's menu bar item.
//
// A thin shell: everything it shows and does goes through the local HTTP API
// of `daybook serve`. On launch it makes sure Daybook is set up and running,
// so opening the app once is the whole installation.

import AppKit
import SwiftUI

// MARK: - Locating Daybook

enum Daybook {
    static var home: URL {
        if let v = ProcessInfo.processInfo.environment["DAYBOOK_HOME"], !v.isEmpty {
            return URL(fileURLWithPath: v)
        }
        return FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent(".daybook")
    }

    static var port: Int {
        let config = home.appendingPathComponent("config.json")
        if let data = try? Data(contentsOf: config),
           let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
           let p = obj["port"] as? Int, p > 0 {
            return p
        }
        return 7788
    }

    static var baseURL: URL { URL(string: "http://127.0.0.1:\(port)")! }

    /// A secret that only programs on this Mac can read, kept in the data
    /// folder by the server. Sending it is what lets this app in where the
    /// server lets nobody in for coming from this machine (`listen public`).
    static var localKey: String? {
        guard let text = try? String(contentsOf: home.appendingPathComponent("local.key"), encoding: .utf8) else { return nil }
        let key = text.trimmingCharacters(in: .whitespacesAndNewlines)
        return key.isEmpty ? nil : key
    }

    /// Where the page opens in the browser: a name instead of a number.
    static var pageURL: URL { URL(string: port == 80 ? "http://daybook.localhost" : "http://daybook.localhost:\(port)")! }

    /// The hub this Mac sends to, when it joined one (`daybook join`): the
    /// reports, briefs and boards are there, not on the local page.
    static var hubURL: URL? {
        let config = home.appendingPathComponent("config.json")
        guard let data = try? Data(contentsOf: config),
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              obj["role"] as? String == "collector",
              let text = obj["hub_url"] as? String,
              let url = URL(string: text),
              url.scheme == "https" || url.scheme == "http" else { return nil }
        return url
    }

    /// The command-line tool: the copy inside the app bundle, else the one on disk.
    static var binary: URL? {
        if let bundled = Bundle.main.resourceURL?.appendingPathComponent("daybook"),
           FileManager.default.isExecutableFile(atPath: bundled.path) {
            return bundled
        }
        let local = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent(".local/bin/daybook")
        return FileManager.default.isExecutableFile(atPath: local.path) ? local : nil
    }

    /// PATH as a terminal would have it. An app started from Finder gets a
    /// bare PATH, and Daybook has to find claude, git, lark-cli and cadence.
    static func loginPath() -> String {
        let shell = ProcessInfo.processInfo.environment["SHELL"] ?? "/bin/zsh"
        let p = Process()
        p.executableURL = URL(fileURLWithPath: shell)
        p.arguments = ["-l", "-i", "-c", "printf '%s' \"$PATH\""]
        let out = Pipe()
        p.standardOutput = out
        p.standardError = FileHandle.nullDevice
        p.standardInput = FileHandle.nullDevice
        do {
            try p.run()
            let data = out.fileHandleForReading.readDataToEndOfFile()
            p.waitUntilExit()
            if let s = String(data: data, encoding: .utf8), s.contains("/") {
                // An interactive shell may print a banner first; PATH is the last line.
                return s.split(separator: "\n").last.map(String.init) ?? s
            }
        } catch {}
        return ProcessInfo.processInfo.environment["PATH"] ?? "/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin"
    }

    /// Runs the command-line tool and waits for it; true when it succeeded.
    @discardableResult
    static func run(_ arguments: [String]) -> Bool {
        guard let bin = binary else { return false }
        let p = Process()
        p.executableURL = bin
        p.arguments = arguments
        p.standardOutput = FileHandle.nullDevice
        p.standardError = FileHandle.nullDevice
        p.standardInput = FileHandle.nullDevice
        do { try p.run() } catch { return false }
        p.waitUntilExit()
        return p.terminationStatus == 0
    }

    /// Runs `daybook init`, which registers the daily run and the web server
    /// with launchd, and links the command onto PATH for agents to call.
    static func setUp() {
        guard let bin = binary else { return }
        let p = Process()
        p.executableURL = bin
        p.arguments = ["init", "--json"]
        var env = ProcessInfo.processInfo.environment
        env["PATH"] = loginPath()
        p.environment = env
        p.standardOutput = FileHandle.nullDevice
        p.standardError = FileHandle.nullDevice
        try? p.run()
        p.waitUntilExit()

        let link = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent(".local/bin/daybook")
        // A link left by an earlier copy of the app points at the old place;
        // a real file there is a command-line install and is left alone.
        let fm = FileManager.default
        if let dest = try? fm.destinationOfSymbolicLink(atPath: link.path), dest != bin.path {
            try? fm.removeItem(at: link)
        }
        if (try? fm.attributesOfItem(atPath: link.path)) == nil {
            try? fm.createDirectory(at: link.deletingLastPathComponent(), withIntermediateDirectories: true)
            try? fm.createSymbolicLink(at: link, withDestinationURL: bin)
        }
    }
}

// MARK: - Language

/// The interface language: the `ui_language` setting, or the system's when
/// that is `auto`. Strings are written in Chinese and looked up for English.
enum UI {
    static var english: Bool {
        let config = Daybook.home.appendingPathComponent("config.json")
        if let data = try? Data(contentsOf: config),
           let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
           let v = obj["ui_language"] as? String, v == "zh" || v == "en" {
            return v == "en"
        }
        return !(Locale.preferredLanguages.first ?? "en").lowercased().hasPrefix("zh")
    }

    /// The appearance setting: nil follows the system.
    static var appearance: NSAppearance? {
        let config = Daybook.home.appendingPathComponent("config.json")
        guard let data = try? Data(contentsOf: config),
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let v = obj["appearance"] as? String else { return nil }
        switch v {
        case "light": return NSAppearance(named: .aqua)
        case "dark": return NSAppearance(named: .darkAqua)
        default: return nil
        }
    }

    static let en: [String: String] = [
        "上次": "Earlier", "昨天": "Yesterday",
        "%d 次对话": "%d prompts", "%d 次提交": "%d commits",
        "已记下，会写进今天的日报": "Noted; it goes into today's report",
        "失败：%@": "Failed: %@",
        "已复制%@的摘要": "Copied the summary (%@)",
        "补充一条：开了什么会、做了什么…": "Add a note: a meeting, something you did…",
        "今天": "Today", "还没有活动。": "Nothing yet.", "另有 %d 个项目": "%d more projects",
        "%@遗留": "Left open (%@)", "不再显示": "Dismiss",
        "Daybook 服务没有在运行。": "Daybook is not running.", "启动": "Start",
        "%d 个来源有问题，打开页面查看": "%d sources have a problem; open the page",
        "新版本 %@": "Version %@ is out", "更新": "Update", "正在更新，稍后会自动重新打开…": "Updating; the app reopens by itself…",
        "打开日报": "Open reports", "复制%@摘要": "Copy summary (%@)", "退出": "Quit",
        "发往 %@ · 上次发送 %@": "Sending to %@ · last sent %@", "连不上 %@：%@": "Cannot reach %@: %@",
        "上次成功 %@": "Last worked %@", "发往 %@ · 还没有发送过": "Sending to %@ · nothing sent yet",
        "没有后台程序在定时发送。在终端运行 daybook join 可以重新登记。": "Nothing sends on a schedule. Run daybook join in a terminal to register it again.",
        "等你点头": "Waiting for your answer", "允许": "Allow", "拒绝": "Deny", "已允许": "Allowed", "已拒绝": "Denied",
        "另有 %d 个": "%d more", "打开 hub": "Open the hub",
    ]
}

func L(_ key: String, _ args: CVarArg...) -> String {
    let format = UI.english ? (UI.en[key] ?? key) : key
    return args.isEmpty ? format : String(format: format, arguments: args)
}

// MARK: - API

struct APIError: LocalizedError {
    let message: String
    var errorDescription: String? { message }
}

enum API {
    static func call(_ method: String, _ path: String, body: [String: Any]? = nil, timeout: TimeInterval = 15) async throws -> [String: Any] {
        var req = URLRequest(url: Daybook.baseURL.appendingPathComponent(path))
        req.httpMethod = method
        req.timeoutInterval = timeout
        req.setValue("1", forHTTPHeaderField: "X-Daybook")
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        if let key = Daybook.localKey { req.setValue(key, forHTTPHeaderField: "X-Daybook-Local") }
        if let body { req.httpBody = try JSONSerialization.data(withJSONObject: body) }
        let (data, resp) = try await URLSession.shared.data(for: req)
        let obj = (try? JSONSerialization.jsonObject(with: data) as? [String: Any]) ?? [:]
        if let http = resp as? HTTPURLResponse, http.statusCode >= 400 {
            throw APIError(message: obj["error"] as? String ?? "HTTP \(http.statusCode)")
        }
        return obj
    }
}

// MARK: - State

struct Activity: Identifiable {
    let id: String
    let project: String
    let host: String
    let span: String
    let detail: String
}

struct CarryItem: Identifiable {
    let id: String
    let text: String
}

/// A Mac that joined a hub, as the menu bar shows it: where it sends and how
/// the last try went. The reports are on the hub, and are read there.
struct HubStatus {
    let host: String
    let okAt: Date?
    let error: String
    let sending: Bool
}

/// Something the hub asked this Mac to do, waiting for a yes or no here.
struct WaitingJob: Identifiable {
    let id: String
    let what: String
}

@MainActor
final class Model: ObservableObject {
    @Published var online = false
    @Published var activity: [Activity] = []
    @Published var carryDate = ""
    @Published var carry: [CarryItem] = []
    @Published var summary = ""
    @Published var pendingNotes: [String] = []
    @Published var hub: HubStatus?
    @Published var waiting: [WaitingJob] = []
    @Published var problems: [String] = []
    @Published var latestVersion = ""
    @Published var updating = false
    @Published var message = ""
    @Published var draft = ""

    private var messageToken = 0

    var todayTitle: String {
        let f = DateFormatter()
        f.locale = Locale(identifier: UI.english ? "en_US" : "zh_CN")
        f.dateFormat = UI.english ? "EEE, MMM d" : "M月d日 EEEE"
        return f.string(from: Date())
    }

    /// "12月18日" for the report the open items come from, or "昨天".
    var carryTitle: String {
        let f = DateFormatter()
        f.dateFormat = "yyyy-MM-dd"
        guard let d = f.date(from: carryDate) else { return L("上次") }
        if Calendar.current.isDateInYesterday(d) { return L("昨天") }
        f.locale = Locale(identifier: UI.english ? "en_US" : "zh_CN")
        f.dateFormat = UI.english ? "MMM d" : "M月d日"
        return f.string(from: d)
    }

    func flash(_ text: String) {
        message = text
        messageToken += 1
        let token = messageToken
        Task {
            try? await Task.sleep(nanoseconds: 4_000_000_000)
            if token == messageToken { message = "" }
        }
    }

    private static let iso: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }()

    private static func date(_ s: String?) -> Date? {
        guard let s else { return nil }
        return iso.date(from: s) ?? ISO8601DateFormatter().date(from: s)
    }

    private static func clock(_ s: String?) -> String {
        guard let date = date(s) else { return "" }
        let f = DateFormatter()
        f.dateFormat = "HH:mm"
        return f.string(from: date)
    }

    /// "14:32" for today, "12月29日 14:32" for an earlier day.
    static func when(_ date: Date) -> String {
        let f = DateFormatter()
        f.locale = Locale(identifier: UI.english ? "en_US" : "zh_CN")
        f.dateFormat = Calendar.current.isDateInToday(date) ? "HH:mm" : (UI.english ? "MMM d HH:mm" : "M月d日 HH:mm")
        return f.string(from: date)
    }

    func refresh() async {
        guard let g = try? await API.call("GET", "api/glance", timeout: 30) else {
            online = false
            return
        }
        online = true
        if let c = g["collector"] as? [String: Any] {
            hub = HubStatus(host: c["hub_host"] as? String ?? "", okAt: Self.date(c["ok_at"] as? String),
                            error: c["error"] as? String ?? "", sending: c["sending"] as? Bool ?? false)
            waiting = (c["waiting"] as? [[String: Any]] ?? []).map {
                WaitingJob(id: $0["id"] as? String ?? "", what: $0["what"] as? String ?? "")
            }
        } else {
            hub = nil
            waiting = []
        }
        activity = (g["activity"] as? [[String: Any]] ?? []).map { a in
            let prompts = a["prompts"] as? Int ?? 0
            let commits = a["commits"] as? Int ?? 0
            var parts: [String] = []
            if prompts > 0 { parts.append(L("%d 次对话", prompts)) }
            if commits > 0 { parts.append(L("%d 次提交", commits)) }
            let first = Self.clock(a["first"] as? String), last = Self.clock(a["last"] as? String)
            let host = a["host"] as? String ?? ""
            let project = a["project"] as? String ?? ""
            return Activity(id: host + "/" + project, project: project, host: host,
                            span: first == last ? first : "\(first)–\(last)",
                            detail: parts.joined(separator: " · "))
        }
        let c = g["carryover"] as? [String: Any] ?? [:]
        carryDate = c["date"] as? String ?? ""
        summary = c["summary"] as? String ?? ""
        carry = (c["items"] as? [[String: Any]] ?? []).map {
            CarryItem(id: $0["id"] as? String ?? "", text: $0["text"] as? String ?? "")
        }
        pendingNotes = (g["notes"] as? [[String: Any]] ?? [])
            .filter { $0["pending"] as? Bool == true }
            .compactMap { $0["text"] as? String }
    }

    /// What the server says about itself: which binary it runs.
    func serverBinary() async -> String? {
        (try? await API.call("GET", "api/days"))?["binary"] as? String
    }

    func checkUpdate() async {
        guard let u = try? await API.call("GET", "api/update", timeout: 30) else { return }
        latestVersion = (u["available"] as? Bool == true) ? (u["latest"] as? String ?? "") : ""
    }

    /// The server starts the updater, which replaces this app and reopens it.
    func installUpdate() async {
        updating = true
        if (try? await API.call("POST", "api/update/install", body: [:])) == nil {
            updating = false
        } else {
            flash(L("正在更新，稍后会自动重新打开…"))
        }
    }

    /// Slow, because it asks every source whether it works; run apart from refresh.
    func checkSources() async {
        guard let status = try? await API.call("GET", "api/status", timeout: 90),
              let checks = status["checks"] as? [[String: Any]] else { return }
        problems = checks.filter { $0["state"] as? String == "problem" }
            .map { "\($0["name"] as? String ?? "")：\($0["detail"] as? String ?? "")" }
    }

    func submit() async {
        let text = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty else { return }
        let today = Self.today()
        do {
            _ = try await API.call("POST", "api/day/\(today)/notes", body: ["text": text])
            flash(L("已记下，会写进今天的日报"))
            draft = ""
            await refresh()
        } catch {
            flash(L("失败：%@", error.localizedDescription))
        }
    }

    static func today() -> String {
        let f = DateFormatter()
        f.dateFormat = "yyyy-MM-dd"
        return f.string(from: Date())
    }

    /// An item the last report left open is a reminder: all there is to do
    /// with it here is to stop showing it.
    func dismiss(_ item: CarryItem) async {
        do {
            _ = try await API.call("POST", "api/carryover/\(carryDate)/\(item.id)", body: ["action": "dismiss"])
            carry.removeAll { $0.id == item.id }
        } catch {
            flash(L("失败：%@", error.localizedDescription))
        }
    }

    /// The answer of the person at this Mac to a job the hub asked for. The
    /// command-line tool records it; nothing here runs the job.
    func decide(_ job: WaitingJob, allow: Bool) async {
        let ok = await Task.detached { Daybook.run(["job", allow ? "allow" : "deny", job.id]) }.value
        if ok {
            waiting.removeAll { $0.id == job.id }
            flash(allow ? L("已允许") : L("已拒绝"))
        } else {
            flash(L("失败：%@", job.id))
        }
        await refresh()
    }

    func copySummary() {
        guard !summary.isEmpty else { return }
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(summary, forType: .string)
        flash(L("已复制%@的摘要", carryTitle))
    }

    func openPage() {
        NSWorkspace.shared.open(Daybook.hubURL ?? Daybook.pageURL)
    }
}

// MARK: - Popover

struct SectionTitle: View {
    let text: String
    var body: some View {
        Text(text).font(.system(size: 11, weight: .semibold)).foregroundStyle(.secondary)
    }
}

struct PopoverView: View {
    @ObservedObject var model: Model
    @FocusState private var inputFocused: Bool

    private func inline(_ s: String) -> AttributedString {
        (try? AttributedString(markdown: s, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace))) ?? AttributedString(s)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            capture
            Divider()
            if model.online, let hub = model.hub {
                // A Mac that joined a hub shows what a hub's own Mac shows:
                // today, and what the last report left open. What only it
                // has comes first (a request waiting for a yes) and last
                // (whether it is sending).
                if !model.waiting.isEmpty {
                    jobs
                    Divider()
                }
                today
                if !model.carry.isEmpty {
                    Divider()
                    carryover
                }
                Divider()
                sending(hub)
            } else if model.online {
                today
                if !model.carry.isEmpty {
                    Divider()
                    carryover
                }
            } else {
                offline
            }
            Divider()
            footer
        }
        .frame(width: 340)
        .onAppear { inputFocused = true }
    }

    private var capture: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(model.todayTitle).font(.system(size: 13, weight: .semibold))
            TextField(L("补充一条：开了什么会、做了什么…"), text: $model.draft)
                .textFieldStyle(.roundedBorder)
                .focused($inputFocused)
                .onSubmit { Task { await model.submit() } }
                .disabled(!model.online)
            if !model.message.isEmpty {
                Text(model.message).font(.system(size: 11)).foregroundStyle(.secondary)
            } else if !model.pendingNotes.isEmpty {
                // What was captured today and is waiting for the next report.
                VStack(alignment: .leading, spacing: 2) {
                    ForEach(Array(model.pendingNotes.suffix(3).enumerated()), id: \.offset) { _, text in
                        Text("＋ " + text).font(.system(size: 11)).foregroundStyle(.secondary).lineLimit(1)
                    }
                }
            }
        }
        .padding(12)
    }

    private var today: some View {
        VStack(alignment: .leading, spacing: 6) {
            SectionTitle(text: L("今天"))
            if model.activity.isEmpty {
                Text(L("还没有活动。")).font(.system(size: 12)).foregroundStyle(.secondary)
            }
            ForEach(model.activity.prefix(6)) { a in
                HStack(alignment: .firstTextBaseline, spacing: 8) {
                    Text(a.host.isEmpty ? a.project : "\(a.project) @\(a.host)")
                        .font(.system(size: 12, weight: .medium)).lineLimit(1)
                    Spacer(minLength: 8)
                    Text(a.detail).font(.system(size: 11)).foregroundStyle(.secondary).lineLimit(1)
                    Text(a.span).font(.system(size: 11).monospacedDigit()).foregroundStyle(.tertiary)
                        .frame(width: 76, alignment: .trailing)
                }
            }
            if model.activity.count > 6 {
                Text(L("另有 %d 个项目", model.activity.count - 6)).font(.system(size: 11)).foregroundStyle(.tertiary)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    /// On a Mac that joined a hub: whether it is sending, in one line while
    /// all is well and in as many as it takes to say what is wrong.
    private func sending(_ hub: HubStatus) -> some View {
        let bad = !hub.error.isEmpty || !hub.sending
        return VStack(alignment: .leading, spacing: 4) {
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                Circle().fill(bad ? Color.orange : (hub.okAt == nil ? Color.secondary : Color.green))
                    .frame(width: 7, height: 7).alignmentGuide(.firstTextBaseline) { $0[.bottom] - 1 }
                if !hub.error.isEmpty {
                    Text(L("连不上 %@：%@", hub.host, hub.error)).font(.system(size: 11))
                        .fixedSize(horizontal: false, vertical: true).lineLimit(3)
                } else if let at = hub.okAt {
                    Text(L("发往 %@ · 上次发送 %@", hub.host, Model.when(at)))
                        .font(.system(size: 11)).foregroundStyle(.secondary).lineLimit(1)
                } else {
                    Text(L("发往 %@ · 还没有发送过", hub.host))
                        .font(.system(size: 11)).foregroundStyle(.secondary).lineLimit(1)
                }
            }
            if !hub.error.isEmpty, let at = hub.okAt {
                Text(L("上次成功 %@", Model.when(at))).font(.system(size: 11)).foregroundStyle(.secondary)
            }
            if !hub.sending {
                Text(L("没有后台程序在定时发送。在终端运行 daybook join 可以重新登记。"))
                    .font(.system(size: 11)).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(.horizontal, 12).padding(.vertical, 9)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    /// What the hub asked this Mac to do and nobody answered yet.
    private var jobs: some View {
        VStack(alignment: .leading, spacing: 6) {
            SectionTitle(text: L("等你点头"))
            ForEach(model.waiting.prefix(4)) { job in
                HStack(alignment: .top, spacing: 6) {
                    Text(job.what).font(.system(size: 12)).fixedSize(horizontal: false, vertical: true)
                    Spacer(minLength: 6)
                    Button(L("允许")) { Task { await model.decide(job, allow: true) } }.controlSize(.small)
                    Button(L("拒绝")) { Task { await model.decide(job, allow: false) } }.controlSize(.small)
                }
            }
            if model.waiting.count > 4 {
                Text(L("另有 %d 个", model.waiting.count - 4)).font(.system(size: 11)).foregroundStyle(.tertiary)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var carryover: some View {
        VStack(alignment: .leading, spacing: 6) {
            SectionTitle(text: L("%@遗留", model.carryTitle))
            ForEach(model.carry.prefix(5)) { item in
                HStack(alignment: .top, spacing: 6) {
                    Text(inline(item.text)).font(.system(size: 12)).fixedSize(horizontal: false, vertical: true)
                    Spacer(minLength: 6)
                    Button { Task { await model.dismiss(item) } } label: {
                        Image(systemName: "xmark.circle")
                    }
                    .buttonStyle(.borderless).help(L("不再显示"))
                }
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var offline: some View {
        VStack(spacing: 10) {
            Text(L("Daybook 服务没有在运行。")).font(.system(size: 12)).foregroundStyle(.secondary)
            Button(L("启动")) {
                Task {
                    await Task.detached { Daybook.setUp() }.value
                    try? await Task.sleep(nanoseconds: 1_000_000_000)
                    await model.refresh()
                }
            }
        }
        .frame(maxWidth: .infinity)
        .padding(.vertical, 30)
    }

    private var footer: some View {
        VStack(alignment: .leading, spacing: 6) {
            if !model.latestVersion.isEmpty {
                HStack {
                    Label(L("新版本 %@", model.latestVersion), systemImage: "arrow.down.circle.fill")
                        .font(.system(size: 11)).foregroundStyle(Color.accentColor)
                    Spacer()
                    Button(L("更新")) { Task { await model.installUpdate() } }
                        .controlSize(.small).disabled(model.updating)
                }
            }
            if !model.problems.isEmpty {
                Label(L("%d 个来源有问题，打开页面查看", model.problems.count), systemImage: "exclamationmark.triangle.fill")
                    .font(.system(size: 11)).foregroundStyle(.orange)
                    .help(model.problems.joined(separator: "\n"))
            }
            HStack {
                Button(model.hub == nil ? L("打开日报") : L("打开 hub")) { model.openPage() }.disabled(!model.online)
                if !model.summary.isEmpty {
                    Button(L("复制%@摘要", model.carryTitle)) { model.copySummary() }
                }
                Spacer()
                Button(L("退出")) { NSApp.terminate(nil) }
            }
            .controlSize(.small)
        }
        .padding(12)
    }
}

// MARK: - App

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate, NSPopoverDelegate {
    private var statusItem: NSStatusItem!
    private let popover = NSPopover()
    private let model = Model()

    func applicationDidFinishLaunching(_ notification: Notification) {
        statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        if let button = statusItem.button {
            button.image = NSImage(systemSymbolName: "book.closed", accessibilityDescription: "Daybook")
            button.action = #selector(toggle)
            button.target = self
        }
        popover.behavior = .transient
        popover.delegate = self
        popover.contentViewController = NSHostingController(rootView: PopoverView(model: model))

        Task {
            await model.refresh()
            // Set up on first launch, when the server is down, and when the
            // server is running some other copy than the one in this app:
            // the app was moved or replaced, and launchd still points at the
            // old place.
            var stale = !model.online
            if model.online, let mine = Daybook.binary?.resolvingSymlinksInPath().path,
               let theirs = await model.serverBinary(), theirs != mine {
                stale = true
            }
            if stale {
                await Task.detached { Daybook.setUp() }.value
                try? await Task.sleep(nanoseconds: 1_500_000_000)
                await model.refresh()
            }
            await model.checkUpdate()
            await model.checkSources()
            updateIcon()
        }
    }

    private func updateIcon() {
        // Filled when something wants a look: the server is down, a source
        // fails, the hub cannot be reached, or a job waits for an answer.
        let hubTrouble = model.hub.map { !$0.error.isEmpty || !$0.sending } ?? false
        let name = (!model.online || !model.problems.isEmpty || hubTrouble || !model.waiting.isEmpty) ? "book.closed.fill" : "book.closed"
        statusItem.button?.image = NSImage(systemSymbolName: name, accessibilityDescription: "Daybook")
    }

    @objc private func toggle() {
        guard let button = statusItem.button else { return }
        if popover.isShown {
            popover.performClose(nil)
            return
        }
        popover.appearance = UI.appearance
        popover.show(relativeTo: button.bounds, of: button, preferredEdge: .minY)
        popover.contentViewController?.view.window?.makeKey()
        NSApp.activate(ignoringOtherApps: true)
        Task {
            await model.refresh()
            updateIcon()
            await model.checkSources()
            updateIcon()
        }
    }
}

// Top-level code runs on the main thread; say so to the compiler.
MainActor.assumeIsolated {
    let app = NSApplication.shared
    let delegate = AppDelegate()
    app.delegate = delegate
    app.setActivationPolicy(.accessory)
    app.run()
}
