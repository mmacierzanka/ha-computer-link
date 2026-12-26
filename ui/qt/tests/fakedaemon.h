#pragma once

#include <QJsonDocument>
#include <QJsonObject>
#include <QLocalServer>
#include <QLocalSocket>
#include <QMap>
#include <QPointer>

using namespace Qt::StringLiterals;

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
#ifdef Q_OS_WIN
        m_server.setSocketOptions(QLocalServer::UserAccessOption); // makes this user the owner, as the client requires
#endif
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
    int refusedStreams = 0; // how many of the next ones, as when the user has too many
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
        if (request == u"GET /v1/events" && refusedStreams > 0) {
            --refusedStreams;
            answer(socket, {500, R"({"error":{"code":"internal","message":"This user has too many open streams"}})"});
            return;
        }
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
