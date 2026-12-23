#pragma once

#include <QDBusArgument>
#include <QDBusConnection>
#include <QDBusError>
#include <QDBusMessage>
#include <QDBusObjectPath>
#include <QDBusVirtualObject>
#include <QElapsedTimer>
#include <QJsonDocument>
#include <QJsonObject>
#include <QLocalServer>
#include <QLocalSocket>
#include <QMap>
#include <QPointer>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

// What the application asked for, in order, over HTTP and D-Bus.
inline QStringList journal;

class FakeDaemon : public QObject
{
    Q_OBJECT

public:
    struct Response {
        int status;
        QByteArray body;
    };

    explicit FakeDaemon(const QString &path)
        : m_path(path)
    {
        connect(&m_server, &QLocalServer::newConnection, this, [this] {
            while (QLocalSocket *socket = m_server.nextPendingConnection()) {
                m_sockets << socket;
                connect(socket, &QLocalSocket::readyRead, this, [this, socket] { read(socket); });
            }
        });
        start();
    }

    void start()
    {
        QLocalServer::removeServer(m_path);
        if (!m_server.listen(m_path))
            qFatal("The fake daemon can't listen");
    }

    void stop()
    {
        m_server.close();
        drop();
    }

    // Closes all connections, but goes on accepting new ones.
    void drop()
    {
        m_streams.clear();
        m_notificationStreams.clear();
        for (const QPointer<QLocalSocket> &socket : std::exchange(m_sockets, {}))
            delete socket.data();
    }

    // Breaks only the streams of notifications.
    void dropNotifications()
    {
        for (const QPointer<QLocalSocket> &socket : std::exchange(m_notificationStreams, {}))
            delete socket.data();
    }

    void sendNotification(const QByteArray &event, const QJsonObject &data)
    {
        for (const QPointer<QLocalSocket> &stream : std::as_const(m_notificationStreams)) {
            if (stream)
                stream->write("event: " + event + "\ndata: " + QJsonDocument(data).toJson(QJsonDocument::Compact)
                              + "\n\n");
        }
    }

    // Changes fields of the status and sends it to the clients.
    void setStatus(const QJsonObject &fields)
    {
        for (auto field = fields.begin(); field != fields.end(); ++field)
            status[field.key()] = field.value();
        sendRaw(event());
    }

    QByteArray event() const
    {
        return "event: status\ndata: " + QJsonDocument(status).toJson(QJsonDocument::Compact) + "\n\n";
    }

    void sendRaw(const QByteArray &data)
    {
        for (const QPointer<QLocalSocket> &stream : std::as_const(m_streams)) {
            if (stream) {
                stream->write(data);
                stream->flush();
            }
        }
    }

    // Answers a request for which `responses` had no entry because `hold` was set.
    void release(const Response &response)
    {
        hold = false;
        if (m_held)
            answer(m_held, response);
    }

    bool isHolding() const { return m_held; }

    qsizetype streams() const { return m_streams.size(); }
    qsizetype notificationStreams() const { return m_notificationStreams.size(); }

    // The slashes are escaped, because moc would take // for a comment, even in a raw string.
    QJsonObject status = QJsonDocument::fromJson(R"({
        "version": "0.2.0", "hostname": "my-pc", "shutdown": null,
        "network": {"interface": "eth0", "mac": "aa:bb:cc:dd:ee:ff", "type": "ethernet", "wake_on_lan": "enabled"},
        "home_assistant": {"state": "connected", "since": "2026-12-22T18:00:00Z", "url": "https:\/\/ha.example.com",
            "page_url": "https:\/\/ha.example.com/config/devices/device/0123456789abcdef0123456789abcdef",
            "error": null}})").object();
    QMap<QString, Response> responses;
    bool sendFirstEvent = true;
    bool knowsNotifications = true; // unlike a daemon older than 0.5.0
    int notificationRequests = 0;
    bool hold = false; // Leave everything except GET without an answer until release().

private:
    void read(QLocalSocket *socket)
    {
        QByteArray &buffer = m_buffers[socket];
        buffer += socket->readAll();
        const qsizetype headEnd = buffer.indexOf("\r\n\r\n");
        if (headEnd < 0)
            return;
        qsizetype length = 0;
        const QList<QByteArray> head = buffer.first(headEnd).split('\n');
        for (const QByteArray &line : head) {
            if (line.toLower().startsWith("content-length:"))
                length = line.sliced(15).trimmed().toInt();
        }
        if (buffer.size() < headEnd + 4 + length)
            return;
        const QByteArray body = buffer.sliced(headEnd + 4, length);
        buffer.clear();

        const QList<QByteArray> words = head.first().split(' ');
        const QString request = QString::fromUtf8(words[0] + ' ' + words[1]);
        if (request == u"GET /v1/events") {
            socket->write("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: identity\r\n\r\n");
            m_streams << socket;
            if (sendFirstEvent)
                socket->write(event());
            return;
        }
        if (request == u"GET /v1/notifications") {
            ++notificationRequests;
            if (knowsNotifications) {
                socket->write("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n: connected\n\n");
                m_notificationStreams << socket;
            } else {
                answer(socket, NotFound);
            }
            return;
        }
        journal << (body.isEmpty() ? request : request + u' ' + QString::fromUtf8(body));
        if (hold && !request.startsWith(u"GET")) {
            m_held = socket;
            return;
        }
        const Response response = responses.value(request, NotFound);
        if (response.status) // else it hangs
            answer(socket, response);
    }

    static void answer(QLocalSocket *socket, const Response &response)
    {
        socket->write("HTTP/1.1 " + QByteArray::number(response.status) + " Fake\r\n"
                      + (response.status == 204 ? QByteArray()
                                                : "Content-Length: " + QByteArray::number(response.body.size()) + "\r\n")
                      + "\r\n" + response.body);
    }

    inline static const Response NotFound{404, R"({"error":{"code":"not_found","message":"No"}})"};
    const QString m_path;
    QLocalServer m_server;
    QList<QPointer<QLocalSocket>> m_sockets;
    QList<QPointer<QLocalSocket>> m_streams;
    QList<QPointer<QLocalSocket>> m_notificationStreams;
    QMap<QLocalSocket *, QByteArray> m_buffers;
    QPointer<QLocalSocket> m_held;
};

// org.freedesktop.systemd1 with one unit.
class FakeSystemd : public QDBusVirtualObject
{
    Q_OBJECT

public:
    explicit FakeSystemd(QDBusConnection bus)
        : m_bus(bus)
    {
        m_bus.registerVirtualObject(u"/org/freedesktop/systemd1"_s, this, QDBusConnection::SubPath);
        if (!m_bus.registerService(u"org.freedesktop.systemd1"_s))
            qFatal("The fake systemd can't start");
    }

    void setUnit(const QVariantMap &properties)
    {
        for (auto property = properties.begin(); property != properties.end(); ++property)
            m_unit[property.key()] = property.value();
        QDBusMessage signal = QDBusMessage::createSignal(UnitPath, u"org.freedesktop.DBus.Properties"_s,
                                                         u"PropertiesChanged"_s);
        signal << u"org.freedesktop.systemd1.Unit"_s << properties << QStringList();
        m_bus.send(signal);
    }

    void setUnit(const QString &active, const QString &unitFile, const QString &load = u"loaded"_s)
    {
        setUnit({{u"LoadState"_s, load}, {u"ActiveState"_s, active}, {u"UnitFileState"_s, unitFile},
                 {u"SubState"_s, QString()}, {u"Result"_s, u"success"_s}, {u"ExecMainStatus"_s, 0}});
    }

    // Answers the LoadUnit call that `hold` left waiting.
    void release()
    {
        hold = false;
        handleMessage(std::exchange(m_held, {}), m_bus);
    }

    bool isHolding() const { return m_held.type() == QDBusMessage::MethodCallMessage; }

    QString introspect(const QString &) const override { return {}; }

    bool handleMessage(const QDBusMessage &message, const QDBusConnection &connection) override
    {
        const QString member = message.member();
        if (member == u"LoadUnit" && member == refuse) {
            connection.send(message.createErrorReply(QDBusError::AccessDenied, u"Access denied"_s));
        } else if (member == u"LoadUnit" && hold) {
            m_held = message;
        } else if (member == u"LoadUnit") {
            connection.send(message.createReply(QVariant::fromValue(QDBusObjectPath(UnitPath))));
        } else if (member == u"GetAll") {
            // Like systemd, give each property only with its own interface.
            const bool service = message.arguments().value(0) == u"org.freedesktop.systemd1.Service"_s;
            QVariantMap properties;
            for (auto property = m_unit.cbegin(); property != m_unit.cend(); ++property) {
                if (service == (property.key() == u"Result" || property.key() == u"ExecMainStatus"))
                    properties[property.key()] = property.value();
            }
            connection.send(message.createReply(properties));
        } else if (member == u"Subscribe") {
            connection.send(message.createReply());
        } else {
            static const QString unit = u"ha-computer-linkd.service"_s;
            static const QMap<QString, QVariantList> expected{
                {u"EnableUnitFiles"_s, {QStringList{unit}, false, false}},
                {u"DisableUnitFiles"_s, {QStringList{unit}, false}},
                {u"Reload"_s, {}},
                {u"StartUnit"_s, {unit, u"replace"_s}},
                {u"StopUnit"_s, {unit, u"replace"_s}},
                {u"RestartUnit"_s, {unit, u"replace"_s}},
                {u"ResetFailedUnit"_s, {unit}},
            };
            if (!expected.contains(member) || message.arguments() != expected[member])
                qFatal("systemd would reject this call");
            journal << member;
            if (!message.isInteractiveAuthorizationAllowed())
                qFatal("systemd would refuse to ask for the password");
            if (member == refuse) {
                connection.send(message.createErrorReply(QDBusError::AccessDenied, u"Access denied"_s));
                return true;
            }
            connection.send(message.createReply());
            if (member == u"EnableUnitFiles")
                setUnit({{u"UnitFileState"_s, u"enabled"_s}});
            else if (member == u"DisableUnitFiles")
                setUnit({{u"UnitFileState"_s, u"disabled"_s}});
            else if (member == u"StartUnit" || member == u"RestartUnit")
                setUnit({{u"ActiveState"_s, u"active"_s}});
            else if (member == u"StopUnit")
                setUnit({{u"ActiveState"_s, u"inactive"_s}});
        }
        return true;
    }

    QString refuse; // This method is answered as if the user had dismissed the password prompt.
    bool hold = false; // Leave LoadUnit without an answer until release().

private:
    inline static const QString UnitPath = u"/org/freedesktop/systemd1/unit/ha_2dcomputer_2dlinkd_2eservice"_s;
    QDBusConnection m_bus;
    QVariantMap m_unit;
    QDBusMessage m_held;
};

// org.freedesktop.Notifications, remembers what is on the screen.
class FakeNotifications : public QDBusVirtualObject
{
    Q_OBJECT

public:
    struct Notification {
        QString title;
        QString text;
        QStringList actions; // key, label, key, label...
        QVariantMap hints;
        int timeout;
    };

    explicit FakeNotifications(QDBusConnection bus)
        : m_bus(bus)
    {
        m_bus.registerVirtualObject(Path, this);
        if (!m_bus.registerService(Name))
            qFatal("The fake notification server can't start");
    }

    void click(uint id, const QString &label)
    {
        const QStringList &actions = visible[id].actions;
        const QString key = actions.value(actions.indexOf(label) - 1);
        m_bus.send(QDBusMessage::createSignal(Path, Name, u"ActivationToken"_s) << id << u"token"_s);
        m_bus.send(QDBusMessage::createSignal(Path, Name, u"ActionInvoked"_s) << id << key);
        if (!visible[id].hints[u"resident"_s].toBool())
            close(id, 2);
    }

    // Answers the Notify call that `hold` left waiting.
    void release()
    {
        hold = false;
        m_bus.send(m_held);
    }

    void close(uint id, uint reason)
    {
        if (visible.remove(id))
            m_bus.send(QDBusMessage::createSignal(Path, Name, u"NotificationClosed"_s) << id << reason);
    }

    QString introspect(const QString &) const override { return {}; }

    bool handleMessage(const QDBusMessage &message, const QDBusConnection &connection) override
    {
        const QVariantList arguments = message.arguments();
        if (message.member() == u"GetCapabilities") {
            connection.send(message.createReply(capabilities));
        } else if (message.member() == u"Notify") {
            // Like Plasma, refuse the same notification twice within a second.
            const QVariantMap hints = qdbus_cast<QVariantMap>(arguments[6]);
            QStringList content{arguments[3].toString(), arguments[4].toString(), hints[u"x-kde-eventId"_s].toString()};
            const QStringList actions = arguments[5].toStringList();
            for (qsizetype i = 0; i < actions.size(); i += 2)
                content << actions[i];
            if (content == m_last && m_sinceLast.durationElapsed() < 1s) {
                ++refused;
                connection.send(message.createErrorReply(
                    u"org.freedesktop.Notifications.Error.ExcessNotificationGeneration"_s, u"Too many"_s));
                return true;
            }
            m_last = content;
            m_sinceLast.start();
            // Like Plasma, show a notification that is no longer there again.
            const uint replaced = arguments[1].toUInt();
            if (visible.contains(replaced))
                ++updated;
            else
                ++shown;
            const uint id = replaced ? replaced : shown;
            visible[id] = {arguments[3].toString().remove(u'\u2060'), arguments[4].toString(), actions, hints,
                           arguments[7].toInt()};
            m_held = message.createReply(id);
            if (!hold)
                connection.send(m_held);
        } else if (message.member() == u"CloseNotification") {
            connection.send(message.createReply());
            close(arguments[0].toUInt(), 3);
        } else {
            return false;
        }
        return true;
    }

    void forgetRefusals()
    {
        refused = 0;
        m_last.clear();
        m_sinceLast.invalidate();
    }

    // KNotification reads them only once.
    QStringList capabilities{u"actions"_s, u"body"_s, u"persistence"_s};
    bool hold = false; // Leave Notify without an answer until release().
    QMap<uint, Notification> visible;
    uint shown = 0; // how many there have been so far
    uint updated = 0; // how many times one of them changed in place
    uint refused = 0;

private:
    inline static const QString Path = u"/org/freedesktop/Notifications"_s;
    inline static const QString Name = u"org.freedesktop.Notifications"_s;
    QDBusConnection m_bus;
    QDBusMessage m_held;
    QStringList m_last;
    QElapsedTimer m_sinceLast;
};
