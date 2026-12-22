#include "agentclient.h"

#include <QDateTime>
#include <QJsonDocument>
#include <QNetworkProxy>
#include <QNetworkReply>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

namespace
{
constexpr auto RetryDelay = 2s;
// The daemon keeps the request open while the user types the password.
constexpr auto AdministratorTimeout = 10min;
}

AgentClient::AgentClient(const QString &socketPath, std::chrono::milliseconds idleTimeout, QObject *parent)
    : QObject(parent)
    , m_socketPath(socketPath)
    , m_idleTimeout(idleTimeout)
{
    m_network.setProxy(QNetworkProxy::NoProxy);
    m_retry.setSingleShot(true);
    m_retry.setInterval(RetryDelay);
    connect(&m_retry, &QTimer::timeout, this, &AgentClient::connectToAgent);
    m_shutdownPassed.setSingleShot(true);
    connect(&m_shutdownPassed, &QTimer::timeout, this, &AgentClient::changed);
}

QNetworkRequest AgentClient::makeRequest(const QString &path, std::chrono::milliseconds timeout) const
{
    QNetworkRequest request(QUrl(u"unix+http://localhost"_s + path));
    request.setAttribute(QNetworkRequest::FullLocalServerNameAttribute, m_socketPath);
    // Without this, Qt keeps the connections that failed and stops sending requests after six of them.
    request.setAttribute(QNetworkRequest::ConnectionCacheExpiryTimeoutSecondsAttribute, 0);
    request.setTransferTimeout(timeout);
    return request;
}

void AgentClient::connectToAgent()
{
    if (m_events)
        return;
    m_retry.stop();
    m_events = m_network.get(makeRequest(u"/v1/events"_s, m_idleTimeout));
    connect(m_events, &QNetworkReply::readyRead, this, &AgentClient::readEvents);
    connect(m_events, &QNetworkReply::finished, this, [this] {
        m_events->deleteLater();
        m_events = nullptr;
        m_retry.start();
        if (m_connected) {
            m_connected = false;
            if (const QDateTime at = shutdownAt(); at.isValid())
                m_shutdownPassed.start(std::chrono::milliseconds(QDateTime::currentDateTimeUtc().msecsTo(at)) + 1s);
            Q_EMIT changed();
        }
    });
}

void AgentClient::readEvents()
{
    // The daemon sends only `status` events, each with its data on a single line.
    while (m_events && m_events->canReadLine()) {
        const QByteArray line = m_events->readLine();
        if (!line.startsWith("data:"))
            continue;
        const QJsonObject status = QJsonDocument::fromJson(line.sliced(5)).object();
        if (status.isEmpty())
            continue;
        m_status = status;
        m_connected = true;
        Q_EMIT changed();
    }
}

QDateTime AgentClient::shutdownAt() const
{
    const QDateTime at = QDateTime::fromString(m_status[u"shutdown"][u"at"].toString(), Qt::ISODate);
    if (!m_connected && at < QDateTime::currentDateTimeUtc())
        return {};
    return at;
}

void AgentClient::send(const QByteArray &verb, const QString &path, const QByteArray &body,
                       std::chrono::milliseconds timeout, const Callback &done)
{
    QNetworkRequest request = makeRequest(path, timeout);
    if (!body.isEmpty())
        request.setHeader(QNetworkRequest::ContentTypeHeader, u"application/json"_s);
    QNetworkReply *reply = m_network.sendCustomRequest(request, verb, body);
    connect(reply, &QNetworkReply::finished, this, [reply, done] {
        reply->deleteLater();
        done({reply->attribute(QNetworkRequest::HttpStatusCodeAttribute).toInt(),
              QJsonDocument::fromJson(reply->readAll()).object()});
    });
}

void AgentClient::loadSettings(const Callback &done, std::chrono::milliseconds timeout)
{
    send("GET", u"/v1/settings"_s, {}, timeout, done);
}

void AgentClient::changeSettings(const QJsonObject &changes, const Callback &done)
{
    send("PATCH", u"/v1/settings"_s, QJsonDocument(changes).toJson(QJsonDocument::Compact), AdministratorTimeout, done);
}

void AgentClient::pair(const QString &url, const QString &code, const Callback &done)
{
    const QJsonObject body{{u"url"_s, url}, {u"code"_s, code}};
    send("POST", u"/v1/pairing"_s, QJsonDocument(body).toJson(QJsonDocument::Compact), AdministratorTimeout, done);
}

void AgentClient::unpair(const Callback &done)
{
    send("DELETE", u"/v1/pairing"_s, {}, AdministratorTimeout, done);
}

void AgentClient::cancelShutdown(const Callback &done)
{
    send("DELETE", u"/v1/shutdown"_s, {}, RequestTimeout, done);
}
