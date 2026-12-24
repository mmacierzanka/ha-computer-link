#include "agentnetwork.h"

#include "adminrequest.h"
#include "elevation.h"
#include "security.h"

#include <QCoreApplication>
#include <QFuture>
#include <QJsonDocument>
#include <QLocalSocket>
#include <QNetworkAccessManager>
#include <QNetworkReply>
#include <QPromise>
#include <QTimer>

#include <winrt/base.h>

#include <thread>
#include <utility>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

namespace
{
const QString LocalSystem = u"S-1-5-18"_s;

// Only this program and the service have the usual name, so any other one comes from HA_COMPUTER_LINK_SOCKET.
bool isTrusted(HANDLE pipe, const QString &name)
{
    const QString owner = ownerOf(pipe);
    if (owner == LocalSystem)
        return true;
    const bool development = name.compare(QStringLiteral(DEFAULT_SOCKET), Qt::CaseInsensitive) != 0;
    return development && !owner.isEmpty() && owner == ownUser();
}

// One request over the pipe, on a connection of its own. QNetworkAccessManager can use a pipe too, but it doesn't tell
// who owns it before it sends the request.
class PipeReply : public QNetworkReply
{
    Q_OBJECT

public:
    PipeReply(const QNetworkRequest &request, const QByteArray &method, const QByteArray &body, QObject *parent);
    ~PipeReply() override;

    void abort() override;
    bool isSequential() const override { return true; }
    qint64 bytesAvailable() const override { return m_content.size() + QNetworkReply::bytesAvailable(); }
    bool canReadLine() const override { return m_content.contains('\n') || QNetworkReply::canReadLine(); }

protected:
    qint64 readData(char *data, qint64 maxSize) override;

private:
    void open();
    void read();
    void readHead();
    // The answer of the service is complete.
    void complete();
    // Sends the same request through the helper that runs as administrator.
    void askAdministrator();
    void finish();
    void setStatus(int status) { setAttribute(QNetworkRequest::HttpStatusCodeAttribute, status); }
    int status() const { return attribute(QNetworkRequest::HttpStatusCodeAttribute).toInt(); }

    const QByteArray m_method;
    const QByteArray m_body;
    const std::shared_ptr<void> m_cancel{CreateEventW(nullptr, TRUE, FALSE, nullptr), CloseHandle};
    QLocalSocket m_socket;
    QTimer m_idle;
    QByteArray m_head;
    QByteArray m_content;
    bool m_hasHead = false;
    bool m_completed = false;
    qint64 m_left = -1; // of the content, -1 when it ends with the connection
};

PipeReply::PipeReply(const QNetworkRequest &request, const QByteArray &method, const QByteArray &body, QObject *parent)
    : QNetworkReply(parent)
    , m_method(method)
    , m_body(body)
{
    setRequest(request);
    setUrl(request.url());
    QIODevice::open(ReadOnly | Unbuffered);
    connect(&m_socket, &QLocalSocket::readyRead, this, &PipeReply::read);
    connect(&m_socket, &QLocalSocket::disconnected, this, [this] {
        if (m_socket.isOpen())
            read();
        complete();
    });
    m_idle.setSingleShot(true);
    connect(&m_idle, &QTimer::timeout, this, &PipeReply::abort);
    m_idle.start(request.transferTimeoutAsDuration());
    QTimer::singleShot(0, this, &PipeReply::open);
}

PipeReply::~PipeReply()
{
    m_socket.disconnect(this); // it reports the end of the connection when the other members are already gone
    SetEvent(m_cancel.get());
}

void PipeReply::open()
{
    if (isFinished())
        return;
    const QString name = request().attribute(QNetworkRequest::FullLocalServerNameAttribute).toString();
    winrt::file_handle pipe(CreateFileW(name.toStdWString().c_str(), GENERIC_READ | GENERIC_WRITE, 0, nullptr,
                                        OPEN_EXISTING,
                                        FILE_FLAG_OVERLAPPED | SECURITY_SQOS_PRESENT | SECURITY_IDENTIFICATION, nullptr));
    if (!pipe && GetLastError() == ERROR_PIPE_BUSY) {
        QTimer::singleShot(20ms, this, &PipeReply::open);
        return;
    }
    if (!pipe || !isTrusted(pipe.get(), name) || !m_socket.setSocketDescriptor(qintptr(pipe.get()))) {
        finish();
        return;
    }
    pipe.detach();
    // The older version of the protocol, because the service would answer the newer one in chunks.
    m_socket.write(m_method + ' ' + url().path().toLatin1() + " HTTP/1.0\r\nHost: localhost\r\nContent-Type: application/json\r\n"
                   "Content-Length: " + QByteArray::number(m_body.size()) + "\r\n\r\n" + m_body);
}

void PipeReply::read()
{
    if (isFinished())
        return;
    const QByteArray data = m_socket.readAll();
    if (data.isEmpty())
        return;
    m_idle.start();
    if (m_hasHead) {
        m_content += data;
    } else {
        m_head += data;
        readHead();
        if (!m_hasHead)
            return;
    }
    if (m_left >= 0 && m_content.size() >= m_left) // nothing reads the content before this
        complete();
    else if (m_left < 0 && !m_content.isEmpty())
        Q_EMIT readyRead();
}

void PipeReply::readHead()
{
    const qsizetype end = m_head.indexOf("\r\n\r\n");
    if (end < 0) {
        if (m_head.size() > 64 * 1024)
            abort();
        return;
    }
    m_hasHead = true;
    m_content = m_head.sliced(end + 4);
    m_head.truncate(end);
    const QList<QByteArray> lines = m_head.split('\n');
    setStatus(lines.first().split(' ').value(1).toInt());
    if (status() == 204)
        m_left = 0;
    for (const QByteArray &line : lines) {
        if (line.toLower().startsWith("content-length:"))
            m_left = line.sliced(15).trimmed().toLongLong();
    }
}

void PipeReply::complete()
{
    if (isFinished() || std::exchange(m_completed, true))
        return;
    if (m_left > m_content.size()) { // cut off
        m_content.clear();
        setStatus(0);
    }
    m_socket.disconnect(this);
    m_socket.abort();
    if (status() == 403)
        askAdministrator();
    else
        finish();
}

void PipeReply::askAdministrator()
{
    QPromise<AdminAnswer> promise;
    promise.future().then(this, [this](const AdminAnswer &answer) {
        if (isFinished())
            return;
        if (answer.outcome != AdminAnswer::Refused) { // else it stays 403
            const QJsonObject failed{{u"error"_s, QJsonObject{{u"code"_s, u"helper_failed"_s}}}};
            setStatus(answer.status);
            const QJsonObject &body = answer.outcome == AdminAnswer::Failed ? failed : answer.body;
            m_content = body.isEmpty() ? QByteArray() : QJsonDocument(body).toJson(QJsonDocument::Compact);
        }
        finish();
    });
    const QString helper = QCoreApplication::applicationDirPath() + u"/ha-computer-linkd.exe"_s;
    std::thread([promise = std::move(promise), method = m_method, path = url().path(), body = m_body, cancel = m_cancel,
                 helper, window = promptParent()]() mutable {
        promise.start();
        const auto launch = [helper, window](const QString &id, const QString &sid) {
            return runElevated(helper, u"--admin-request %1 %2"_s.arg(id, sid), window);
        };
        promise.addResult(sendAdminRequest(method, path, body, launch, cancel));
        promise.finish();
    }).detach();
}

void PipeReply::abort()
{
    if (isFinished())
        return;
    SetEvent(m_cancel.get());
    m_socket.disconnect(this);
    m_socket.abort();
    m_content.clear();
    setStatus(0);
    finish();
}

void PipeReply::finish()
{
    m_idle.stop();
    setFinished(true);
    Q_EMIT finished();
}

qint64 PipeReply::readData(char *data, qint64 maxSize)
{
    if (m_content.isEmpty())
        return isFinished() ? -1 : 0;
    const qint64 count = qMin(maxSize, m_content.size());
    memcpy(data, m_content.constData(), size_t(count));
    m_content.remove(0, count);
    return count;
}

class PipeNetwork : public QNetworkAccessManager
{
public:
    using QNetworkAccessManager::QNetworkAccessManager;

protected:
    QNetworkReply *createRequest(Operation operation, const QNetworkRequest &request, QIODevice *body) override
    {
        const QByteArray method = operation == GetOperation
            ? "GET"_ba
            : request.attribute(QNetworkRequest::CustomVerbAttribute).toByteArray();
        return new PipeReply(request, method, body ? body->readAll() : QByteArray(), this);
    }
};
}

QNetworkAccessManager *createAgentNetwork(QObject *parent)
{
    return new PipeNetwork(parent);
}

#include "agentnetwork.moc"
