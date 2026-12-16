package dev.remotecode.ui

import dev.remotecode.R
import dev.remotecode.i18n.appString
import androidx.compose.animation.core.tween
import androidx.activity.BackEventCompat
import androidx.compose.animation.core.FastOutSlowInEasing
import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.slideInHorizontally
import androidx.compose.animation.slideOutHorizontally
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.LoadingIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.lifecycle.Lifecycle
import androidx.navigation.NavGraphBuilder
import androidx.navigation.compose.NavHost
import androidx.navigation.compose.composable
import androidx.navigation.compose.currentBackStackEntryAsState
import androidx.navigation.compose.rememberNavController
import androidx.navigation.toRoute
import androidx.navigation.NavDestination.Companion.hasRoute
import dev.remotecode.data.CodeQuoteDrafts
import dev.remotecode.data.ServerConfig
import dev.remotecode.data.connectionIdentity
import dev.remotecode.MainActivity
import dev.remotecode.RemoteCodeApp
import dev.remotecode.notificationServerId
import dev.remotecode.ui.chat.ChatScreen
import dev.remotecode.ui.history.HistoryScreen
import dev.remotecode.ui.history.LocalOpenServerPicker
import dev.remotecode.ui.history.ServerPickerDialog
import dev.remotecode.ui.sessions.SessionsScreen
import dev.remotecode.ui.sessions.UsageDashboardScreen
import dev.remotecode.ui.settings.SettingsScreen
import dev.remotecode.ui.setup.SetupScreen
import dev.remotecode.ui.common.ConfirmationDialog
import dev.remotecode.ui.common.TextButtonDialog
import dev.remotecode.ui.common.hapticArea
import dev.remotecode.ui.common.runUiRequest
import kotlinx.coroutines.launch
import kotlinx.serialization.Serializable

@Serializable data class SetupRoute(val addServer: Boolean = false)
@Serializable object SessionsRoute
@Serializable object UsageDashboardRoute
@Serializable object DesktopRoute
@Serializable data class ChatRoute(val id: String)
@Serializable object HistoryRoute
@Serializable object SettingsRoute
@Serializable object AppearanceRoute
@Serializable object ManageRoute

@Serializable data class AgentManageRoute(val provider: String)
@Serializable object NetLogRoute
@Serializable object ControlPathsRoute
@Serializable data class TerminalsRoute(val cwd: String = "")
@Serializable data class TerminalRoute(val id: String)
@Serializable data class ProjectFilesRoute(val sessionId: String)
@Serializable data class ProjectEditorRoute(val sessionId: String, val path: String)

private inline fun <reified T : Any> NavGraphBuilder.backDestination(
    noinline onBack: () -> Unit,
    crossinline screen: @Composable (() -> Unit) -> Unit,
) = composable<T> { screen(onBack) }

private inline fun <reified T : Any> NavGraphBuilder.routeDestination(crossinline screen: @Composable (T) -> Unit) =
    composable<T> { screen(it.toRoute<T>()) }

@Composable
fun AppNav(activity: MainActivity) {
    val repo = RemoteCodeApp.instance.repository
    val settings by repo.settings.collectAsState()
    val activeIdentity by repo.activeServerIdentity.collectAsState()
    var showHistoryOnServer by remember { mutableStateOf<String?>(null) }

    val s = settings
    val serverToken = s?.server?.token
    if (s == null || serverToken != activeIdentity?.token) {
        Surface(Modifier.fillMaxSize()) {
            Box(contentAlignment = Alignment.Center) { LoadingIndicator() }
        }
        return
    }

    key(serverToken) {
        val pendingHistory = showHistoryOnServer
        val pair by activity.pairRequest.collectAsState()
        val openSession by activity.openSession.collectAsState()
        val scope = rememberCoroutineScope()
        val nav = rememberNavController()
        val goBack: () -> Unit = { nav.popBackStack() }
        val current by nav.currentBackStackEntryAsState()
        val visibleChatId = current?.takeIf { it.destination.hasRoute<ChatRoute>() }?.toRoute<ChatRoute>()?.id
        var showServerPicker by remember { mutableStateOf(false) }
        var pairingFailure by remember { mutableStateOf(false) }

        DisposableEffect(visibleChatId) {
            repo.visibleSession.value = visibleChatId
            onDispose { repo.visibleSession.compareAndSet(visibleChatId, null) }
        }

        fun showHome() = nav.navigate(SessionsRoute) {
            popUpTo(nav.graph.id) { inclusive = false }
            launchSingleTop = true
        }

        fun openChatAboveHome(id: String, singleTop: Boolean = false) = nav.navigate(ChatRoute(id)) {
            popUpTo(SessionsRoute)
            launchSingleTop = singleTop
        }
        fun openTerminal(id: String) = nav.navigate(TerminalRoute(id))

        suspend fun changeServer(historyToken: String?, change: suspend () -> Boolean): Boolean {
            if (historyToken == null) return change()
            showHistoryOnServer = historyToken
            return runUiRequest(onError = { error ->
                showHistoryOnServer = null
                throw error
            }) {
                change().also { if (!it) showHistoryOnServer = null }
            }
        }

        suspend fun acceptPair(target: ServerConfig, adding: Boolean) {
            val newHost = serverToken != target.token
            changeServer(target.token.takeIf { adding && newHost }) {
                repo.settingsStore.mergePair(target)
            }
            if (!newHost) {
                if (adding) showHistoryOnServer = target.token else showHome()
            }
        }

        LaunchedEffect(pendingHistory) {
            if (serverToken != null && pendingHistory == serverToken) {
                showHistoryOnServer = null
                showHome()
                nav.navigate(HistoryRoute)
            }
        }

        CompositionLocalProvider(
            LocalOpenServerPicker provides { showServerPicker = true },
            dev.remotecode.ui.chat.LocalProjectEditor provides { sessionId, path -> nav.navigate(ProjectEditorRoute(sessionId, path)) },
            dev.remotecode.ui.chat.LocalCodeQuote provides { sessionId, source, quote ->
                check(repo.api.server?.connectionIdentity() == source) { appString(R.string.core_quote_server_changed) }
                check(repo.sessions.value.any { it.id == sessionId }) { appString(R.string.core_quote_session_not_found) }
                CodeQuoteDrafts.add(source, sessionId, quote)
                val current = nav.currentBackStackEntry
                val sameChat = current != null && current.destination.hasRoute<ChatRoute>() && current.toRoute<ChatRoute>().id == sessionId
                if (!sameChat && !nav.popBackStack(ChatRoute(sessionId), inclusive = false)) {
                    openChatAboveHome(sessionId, singleTop = true)
                }
            },
        ) {
        Surface(Modifier.fillMaxSize().then(dev.remotecode.ui.common.hapticArea()), color = MaterialTheme.colorScheme.surface) {
            NavHost(
                navController = nav,
                startDestination = if (s.server == null) SetupRoute() else SessionsRoute,
                enterTransition = { slideInHorizontally(tween(320)) { it / 3 } + fadeIn(tween(220)) },
                exitTransition = { slideOutHorizontally(tween(320)) { -it / 6 } + fadeOut(tween(160)) },
                popEnterTransition = { slideInHorizontally(tween(200, easing = FastOutSlowInEasing)) { -it / 4 } },
                popExitTransition = { slideOutHorizontally(tween(200, easing = FastOutSlowInEasing)) { it } },
                // 既定の縮小を避け、戻るジェスチャーに追従する。
                predictivePopEnterTransition = { edge -> slideInHorizontally(tween(200, easing = LinearEasing)) { w -> if (edge == BackEventCompat.EDGE_RIGHT) w / 4 else -w / 4 } },
                predictivePopExitTransition = { edge -> slideOutHorizontally(tween(200, easing = LinearEasing)) { w -> if (edge == BackEventCompat.EDGE_RIGHT) -w else w } },
            ) {
                routeDestination<SetupRoute> { (adding) ->
                    SetupScreen(
                        initial = if (adding) null else s.server,
                        adding = adding,
                        canGoBack = s.server != null && nav.previousBackStackEntry != null,
                        onBack = goBack,
                        onScan = activity::startPairingScan,
                        onPair = { target -> acceptPair(target, adding) },
                    )
                }
                composable<SessionsRoute> {
                    SessionsScreen(
                        onOpen = { nav.navigate(ChatRoute(it)) },
                        onOpenTerminal = ::openTerminal,
                        onOpenUsage = { nav.navigate(UsageDashboardRoute) { launchSingleTop = true } },
                        onHistory = { nav.navigate(HistoryRoute) },
                        onDesktop = { nav.navigate(DesktopRoute) },
                        onSettings = { nav.navigate(SettingsRoute) },
                        onPairing = { nav.navigate(SetupRoute()) },
                    )
                }
                backDestination<UsageDashboardRoute>(goBack) { UsageDashboardScreen(onBack = it) }
                backDestination<DesktopRoute>(goBack) { dev.remotecode.ui.desktop.DesktopScreen(onBack = it) }
                composable<ChatRoute> { entry ->
                    val route = entry.toRoute<ChatRoute>()
                    val lifecycleState by entry.lifecycle.currentStateFlow.collectAsState()
                    ChatScreen(
                        sessionId = route.id,
                        onBack = goBack,
                        onTerminals = { cwd -> nav.navigate(TerminalsRoute(cwd)) },
                        onOpenTerminal = ::openTerminal,
                        onProjectFiles = { nav.navigate(ProjectFilesRoute(route.id)) },
                        isForeground = current == entry && lifecycleState == Lifecycle.State.RESUMED,
                        onOpenSession = { id ->
                            if (nav.currentBackStackEntry == entry) openChatAboveHome(id, singleTop = true)
                        },
                        onOpenAgentChat = { id ->
                            if (nav.currentBackStackEntry == entry) nav.navigate(ChatRoute(id))
                        },
                    )
                }
                routeDestination<ProjectFilesRoute> { route ->
                    dev.remotecode.ui.files.ProjectFilesScreen(route.sessionId, onBack = goBack, onEdit = { path -> nav.navigate(ProjectEditorRoute(route.sessionId, path)) })
                }
                routeDestination<ProjectEditorRoute> { (sessionId, path) ->
                    dev.remotecode.ui.files.ProjectEditorScreen(sessionId, path, onBack = goBack)
                }
                composable<HistoryRoute> {
                    HistoryScreen(
                        onBack = goBack,
                        onOpen = { openChatAboveHome(it) },
                        onOpenTerminal = ::openTerminal,
                    )
                }
                composable<SettingsRoute> {
                    SettingsScreen(
                        onBack = goBack,
                        onChangeServer = { nav.navigate(SetupRoute()) },
                        onAppearance = { nav.navigate(AppearanceRoute) },
                        onManage = { p -> if (p == "claude") nav.navigate(ManageRoute) else nav.navigate(AgentManageRoute(p)) },
                        onNetLog = { nav.navigate(NetLogRoute) },
                        onTerminals = { nav.navigate(TerminalsRoute()) },
                        onControlPaths = { nav.navigate(ControlPathsRoute) },
                    )
                }
                backDestination<NetLogRoute>(goBack) { dev.remotecode.ui.settings.NetLogScreen(onBack = it) }
                backDestination<ControlPathsRoute>(goBack) { dev.remotecode.ui.settings.ControlPathsScreen(onBack = it) }
                backDestination<ManageRoute>(goBack) { dev.remotecode.ui.settings.ManageScreen(onBack = it) }
                routeDestination<AgentManageRoute> { (provider) ->
                    dev.remotecode.ui.settings.AgentManageScreen(provider, onBack = goBack)
                }
                routeDestination<TerminalsRoute> { (cwd) ->
                    dev.remotecode.ui.terminal.TerminalsScreen(cwd, onBack = goBack, onOpen = ::openTerminal)
                }
                routeDestination<TerminalRoute> { (id) ->
                    dev.remotecode.ui.terminal.TerminalScreen(id, onBack = goBack)
                }
                backDestination<AppearanceRoute>(goBack) { dev.remotecode.ui.settings.AppearanceScreen(onBack = it) }
            }
        }
        }

        if (showServerPicker && s.server != null) {
            ServerPickerDialog(
                servers = s.savedServers,
                active = s.server,
                onDismiss = { showServerPicker = false },
                onAdd = {
                    showServerPicker = false
                    nav.navigate(SetupRoute(addServer = true))
                },
                onSelect = { target -> changeServer(target.token) { repo.settingsStore.selectServer(target.token) } },
                onForget = { repo.settingsStore.forgetServer(it.token) },
            )
        }

        LaunchedEffect(openSession, s.server, activeIdentity) {
            val target = openSession ?: return@LaunchedEffect
            val current = repo.activeHost(serverToken) ?: return@LaunchedEffect
            if (activity.openSession.compareAndSet(target, null) && current.notificationServerId() == target.serverId) {
                openChatAboveHome(target.sessionId)
            }
        }

        val p = pair
        val dismissPair = { activity.pairRequest.value = null }
        if (p != null && dev.remotecode.data.cleartextBlocked(p.url)) {
            // 平文 HTTP は USB 接続だけ許可する。
            TextButtonDialog(dismissPair, stringResource(R.string.core_pair_server_blocked), modifier = hapticArea()) {
                Text("${p.url}\n\n${dev.remotecode.data.CLEARTEXT_BLOCKED_MESSAGE}")
            }
        } else if (p != null) {
            ConfirmationDialog(
                stringResource(R.string.core_pair_confirm),
                stringResource(R.string.core_pair_connect),
                stringResource(R.string.core_cancel),
                onDismiss = dismissPair,
                onConfirm = {
                    val entry = nav.currentBackStackEntry
                    val adding = entry?.takeIf { it.destination.hasRoute<SetupRoute>() }?.toRoute<SetupRoute>()?.addServer == true
                    dismissPair()
                    scope.launch { runUiRequest({ pairingFailure = true }) { acceptPair(p, adding) } }
                },
            ) { Text("${p.name.ifBlank { "PC" }}\n${p.url}" + if (p.hasAccess) stringResource(R.string.core_pair_access_token_included) else "") }
        }
        if (pairingFailure) {
            TextButtonDialog(onDismiss = { pairingFailure = false }, modifier = hapticArea()) {
                Text(stringResource(R.string.server_picker_failed))
            }
        }
    }
}
