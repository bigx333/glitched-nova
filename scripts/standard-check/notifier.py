"""Takes the place of the desktop's notification service: writes each
notification to a file, and clicks one when asked to (standin.Test.Click)."""
import json, sys
import dbus, dbus.service
from dbus.mainloop.glib import DBusGMainLoop
from gi.repository import GLib

NAME, PATH = "org.freedesktop.Notifications", "/org/freedesktop/Notifications"


class Notifier(dbus.service.Object):
    last = 0

    @dbus.service.method(NAME, in_signature="susssasa{sv}i", out_signature="u")
    def Notify(self, app, replaces, icon, title, body, actions, hints, timeout):
        Notifier.last += 1
        n = int(replaces) or Notifier.last
        with open(sys.argv[1], "a") as f:
            f.write(json.dumps([n, str(title), str(body)]) + "\n")
        return n

    @dbus.service.method(NAME, in_signature="u")
    def CloseNotification(self, n):
        self.NotificationClosed(n, 3)

    @dbus.service.method(NAME, out_signature="as")
    def GetCapabilities(self):
        return ["body", "actions"]

    @dbus.service.method(NAME, out_signature="ssss")
    def GetServerInformation(self):
        return "standin", "test", "1", "1.2"

    @dbus.service.signal(NAME, signature="uu")
    def NotificationClosed(self, n, reason):
        pass

    @dbus.service.signal(NAME, signature="us")
    def ActionInvoked(self, n, key):
        pass

    @dbus.service.method("standin.Test", in_signature="u")
    def Click(self, n):
        self.ActionInvoked(n, "default")


DBusGMainLoop(set_as_default=True)
b = dbus.SessionBus()
name = dbus.service.BusName(NAME, b)
Notifier(b, PATH)
GLib.MainLoop().run()
