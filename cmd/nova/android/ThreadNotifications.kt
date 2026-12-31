package dev.mygo

import android.app.ActivityManager
import android.app.KeyguardManager
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.os.Build
import com.google.firebase.messaging.FirebaseMessagingService
import com.google.firebase.messaging.RemoteMessage
import org.json.JSONArray
import org.json.JSONObject

private const val GROUP = "nova.threads"
private const val CLICK = "mygo.notification"

// Android's automatic summary only launches the app. Give ours a click of
// its own. The tag and ID of each child stay the ones MyGo removes.
private fun showThread(ctx: Context, link: String, title: String, body: String) {
    val manager = ctx.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
    val channel = "mygo"
    if (manager.getNotificationChannel(channel) == null) {
        manager.createNotificationChannel(NotificationChannel(channel, "Glitched Nova", NotificationManager.IMPORTANCE_DEFAULT))
    }
    fun note(id: String): Notification.Builder {
        val open = Intent(ctx, MyGoActivity::class.java).setAction(id)
            .putExtra(CLICK, id).addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP)
        val tap = PendingIntent.getActivity(ctx, 0, open, PendingIntent.FLAG_IMMUTABLE)
        return Notification.Builder(ctx, channel).setGroup(GROUP).setGroupAlertBehavior(Notification.GROUP_ALERT_CHILDREN)
            .setSmallIcon(notificationIcon(ctx)).setContentIntent(tap)
    }
    manager.notify(link, 0, note(link).setContentTitle(title).setContentText(body)
        .setStyle(Notification.BigTextStyle().bigText(body)).setAutoCancel(true).build())
    manager.notify(GROUP, 0, note(GROUP).setContentTitle("Glitched Nova").setGroupSummary(true).build())
}

class ThreadNotifications : MyGoPlugin {
    init {
        // An earlier installation may already have let Play services post
        // notifications without delivering them to the app.
        val manager = PluginHost.context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        if (Build.VERSION.SDK_INT >= 29 && manager.notificationDelegate == "com.google.android.gms") {
            manager.notificationDelegate = null
        }
        // Snapshot the actual children at tap time, before the app resumes
        // and removes answered questions. Preserve the push plugin's listener.
        val previous = PluginHost.onIntent
        PluginHost.onIntent = { intent ->
            previous?.invoke(intent)
            if (intent.getStringExtra(CLICK) == GROUP) {
                val links = manager.activeNotifications.filter {
                    it.notification.group == GROUP && it.tag != GROUP
                }.map { it.tag }
                intent.putExtra(CLICK, GROUP + ":" + JSONArray(links))
            }
        }
    }

    override fun call(method: String, args: JSONObject, reply: PluginReply) {
        showThread(PluginHost.context, args.getString("link"), args.getString("title"), args.getString("body"))
        reply.success(null)
    }
}

// Firebase normally posts background notifications itself, without a group.
// Keep its duplicate detection and acknowledgements, but deliver thread
// notifications as data so they use the same group while Go isn't running.
class ThreadPushService : FirebaseMessagingService() {
    override fun handleIntent(intent: Intent) {
        if (intent.getStringExtra("link")?.startsWith("nova://thread/") == true) {
            RemoteMessage(intent.extras!!).notification?.let {
                intent.putExtra("title", it.title).putExtra("body", it.body.orEmpty())
                intent.removeExtra("gcm.n.e")
                intent.removeExtra("gcm.notification.e")
            }
        }
        super.handleIntent(intent)
    }

    override fun onNewToken(token: String) = PluginHost.emit("push", "token", token)

    // As in Firebase, leave foreground messages to the app, which knows
    // whether their thread is already on screen.
    private fun foreground(): Boolean {
        if ((getSystemService(KEYGUARD_SERVICE) as KeyguardManager).isKeyguardLocked) return false
        val info = ActivityManager.RunningAppProcessInfo()
        ActivityManager.getMyMemoryState(info)
        return info.importance == ActivityManager.RunningAppProcessInfo.IMPORTANCE_FOREGROUND
    }

    override fun onMessageReceived(message: RemoteMessage) {
        val data = JSONObject(message.data)
        val link = data.optString("link")
        if (link.startsWith("nova://thread/") && !foreground()) {
            showThread(this, link, data.optString("title"), data.optString("body"))
            return
        }
        message.notification?.let { data.put("title", it.title).put("body", it.body) }
        PluginHost.emit("push", "message", data)
    }
}
