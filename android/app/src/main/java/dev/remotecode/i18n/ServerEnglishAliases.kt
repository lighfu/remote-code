package dev.remotecode.i18n

import dev.remotecode.R

private val serverEnglishAliases = mapOf(
    "Disabled" to listOf("無効", "無効にしました"),
    "Reasoning Effort" to listOf("推論の強さ"),
    "Auto" to listOf("自動", "自動判定"),
    "Confirm every time" to listOf("毎回確認"),
    "Plugin" to listOf("プラグイン"),
    "Conversation (You)" to listOf("会話（あなたの発言）"),
    "Conversation (Antigravity)" to listOf("会話（Antigravity の返答）"),
    "Thinking" to listOf("推論"),
    "Tool execution (calls and results)" to listOf("ツールの実行（呼び出しと結果）"),
    "System notification" to listOf("システムからの知らせ"),
    "Follow PC settings" to listOf("PCの設定どおり"),
    "Run in default Antigravity mode on PC" to listOf("PC の Antigravity の既定のモードで動かします"),
    "Ask every time" to listOf("毎回確認"),
    "Ask before every file edit or command execution" to listOf("ファイル編集やコマンド実行のたびに確認します"),
    "Apply automatically" to listOf("編集は自動"),
    "Allow file edits automatically and ask for commands" to listOf("ファイル編集は自動で許可し、コマンドは確認します"),
    "Allow edits and safe commands automatically; ask only for irreversible actions" to listOf("編集と安全なコマンドは自動で許可し、取り消せない操作だけ確認します"),
    "Plan mode" to listOf("計画モード"),
    "Plan thoroughly before execution" to listOf("実行の前に、じっくり計画を立てます"),
    "Weekly" to listOf("今週"),
    "Usage quota" to listOf("利用枠"),
    "5-hour limit reset (once a week)" to listOf("5時間の上限のリセット（週 1 回）"),
    "Run in default Claude Code mode on PC" to listOf("PC の Claude Code の既定モードで動かします"),
    "Allow safe actions automatically; ask only when unsure" to listOf("安全な操作は自動で許可し、判断できないものだけ確認します"),
    "Plan with read-only operations and ask for approval before execution" to listOf("読み取りだけで計画を立て、実行前に承認を求めます"),
    "Allow all" to listOf("すべて許可"),
    "Run everything without asking. Use only for trusted work" to listOf("確認なしで何でも実行します。信頼できる作業だけに"),
    "Diagrams" to listOf("図"),
    "Allow (Apply automatically)" to listOf("承認（編集は自動）"),
    "Allow (Ask every time)" to listOf("承認（毎回確認）"),
    "Continue planning" to listOf("計画を続ける"),
    "Reject" to listOf("拒否"),
    "System prompt (Codex basic instructions)" to listOf("システムプロンプト（Codex の基本の指示）"),
    "Developer instructions (permissions, mode, etc.)" to listOf("開発者向けの指示（権限・モードなど）"),
    "Images" to listOf("画像"),
    "Reset quota" to listOf("利用枠のリセット"),
    "Run with approval and sandbox settings from ~/.codex/config.toml" to listOf("~/.codex/config.toml の承認・サンドボックス設定で動かします"),
    "Read files only. Ask for modifications and commands" to listOf("ファイルを読むだけ。変更やコマンドは確認します"),
    "Auto in workspace" to listOf("作業フォルダ内は自動"),
    "Edits and commands in workspace are automatic; ask when accessing outside" to listOf("作業フォルダ内の編集とコマンドは自動、外に出るときは確認します"),
    "Ask for everything unless determined safe" to listOf("安全と判断できるもの以外はすべて確認します"),
    "Full access" to listOf("フルアクセス"),
    "Reject and abort" to listOf("拒否して中断"),
    "Command" to listOf("コマンド"),
    "From another screen" to listOf("ほかの画面から"),
    "Waiting for confirmation" to listOf("確認待ち"),
    "Idle" to listOf("待機中"),
    "Not configured" to listOf("未設定"),
)

private val generatedEnglishAliases = GeneratedServerLabels.englishAliases()
private val generatedMessageResources = GeneratedServerLabels.messages()

fun serverMessageCandidates(value: String): List<String> =
    serverEnglishAliases[value]?.let { listOf(value) + it }
        ?: listOfNotNull(value, generatedEnglishAliases[value])

internal inline fun AppStringResolver.findServerLabel(value: String, resource: (String) -> Int?): String? =
    serverMessageCandidates(value).firstNotNullOfOrNull(resource)?.let { text(it) }

private val serverMessageResources = mapOf(
    "ほかの画面から" to R.string.core_origin_other_screen,
    "PCから" to R.string.core_origin_pc,
)

fun localizedServerMessage(value: String, strings: AppStringResolver = applicationStrings): String =
    strings.findServerLabel(value) { candidate ->
        serverMessageResources[candidate] ?: generatedMessageResources[candidate] ?: controlPathResource(candidate)
    } ?: value
