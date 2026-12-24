#include "adminrequest.h"

#include "security.h"

#include <QDeadlineTimer>
#include <QJsonDocument>
#include <QRandomGenerator>

#include <winrt/base.h>

#include <sddl.h>

#include <algorithm>
#include <array>
#include <atomic>
#include <iterator>
#include <thread>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

namespace
{
constexpr auto HelloTime = 2s;
constexpr qsizetype HelloSize = 1024;
constexpr qsizetype AnswerSize = 1024 * 1024;

struct Launching {
    winrt::handle finished{CreateEventW(nullptr, TRUE, FALSE, nullptr)};
    std::atomic<DWORD> error = ERROR_SUCCESS;
};

// Whether the group Administrators is enabled in the token of the program that sent the last message.
bool isAdministrator(HANDLE pipe)
{
    if (!ImpersonateNamedPipeClient(pipe))
        return false;
    winrt::handle token;
    const bool opened = OpenThreadToken(GetCurrentThread(), TOKEN_QUERY, TRUE, token.put());
    if (!RevertToSelf())
        qFatal("The thread can't stop impersonating the client of the pipe");
    BYTE administrators[SECURITY_MAX_SID_SIZE];
    DWORD size = sizeof administrators;
    BOOL member = FALSE;
    return opened && CreateWellKnownSid(WinBuiltinAdministratorsSid, nullptr, administrators, &size)
        && CheckTokenMembership(token.get(), administrators, &member) && member;
}

class RequestPipe
{
public:
    RequestPipe(HANDLE cancel, const std::shared_ptr<Launching> &launching, std::chrono::milliseconds patience)
        : m_cancel(cancel)
        , m_launching(launching)
        , m_patience(patience)
    {
    }

    bool create(const QString &id, const QString &user);
    // Waits for a client that is an administrator.
    bool accept();
    bool write(const QByteArray &data);
    // One line, empty when none came.
    QByteArray readLine(qsizetype limit, QDeadlineTimer deadline = QDeadlineTimer::Forever);
    bool dismissed() const { return m_dismissed; }

private:
    // Waits for an operation that has been started with m_operation.
    bool finish(BOOL started, QDeadlineTimer deadline, DWORD *transferred = nullptr);

    const HANDLE m_cancel;
    const std::shared_ptr<Launching> m_launching;
    const std::chrono::milliseconds m_patience;
    winrt::handle m_event{CreateEventW(nullptr, TRUE, FALSE, nullptr)};
    winrt::file_handle m_pipe;
    OVERLAPPED m_operation{};
    QDeadlineTimer m_deadline = QDeadlineTimer::Forever; // for the right client, runs once the helper has started
    bool m_launched = false;
    bool m_accepted = false;
    bool m_dismissed = false;
    bool m_ended = false;
};

bool RequestPipe::create(const QString &id, const QString &user)
{
    const std::wstring name = uR"(\\.\pipe\ha-computer-link-request-%1)"_s.arg(id).toStdWString();
    const std::wstring access = u"O:%1D:P(A;;GA;;;%1)(A;;GA;;;BA)"_s.arg(user).toStdWString();
    SECURITY_ATTRIBUTES security{sizeof security, nullptr, FALSE};
    if (!ConvertStringSecurityDescriptorToSecurityDescriptorW(access.c_str(), SDDL_REVISION_1,
                                                              &security.lpSecurityDescriptor, nullptr))
        return false;
    m_pipe.attach(CreateNamedPipeW(name.c_str(), PIPE_ACCESS_DUPLEX | FILE_FLAG_OVERLAPPED | FILE_FLAG_FIRST_PIPE_INSTANCE,
                                   PIPE_TYPE_BYTE | PIPE_READMODE_BYTE | PIPE_WAIT | PIPE_REJECT_REMOTE_CLIENTS, 1, 4096,
                                   4096, 0, &security));
    LocalFree(security.lpSecurityDescriptor);
    return bool(m_pipe);
}

bool RequestPipe::finish(BOOL started, QDeadlineTimer deadline, DWORD *transferred)
{
    DWORD ignored = 0;
    if (!transferred)
        transferred = &ignored;
    const DWORD error = started ? ERROR_SUCCESS : GetLastError();
    if (error == ERROR_PIPE_CONNECTED)
        return true;
    if (error != ERROR_SUCCESS && error != ERROR_IO_PENDING)
        return false;
    for (;;) {
        const HANDLE handles[] = {m_cancel, m_event.get(), m_launching->finished.get()};
        const QDeadlineTimer end = m_accepted ? deadline : std::min(deadline, m_deadline);
        const DWORD timeout = end.isForever() ? INFINITE : DWORD(end.remainingTime());
        const DWORD signalled = WaitForMultipleObjects(m_launched ? 2 : 3, handles, FALSE, timeout);
        if (signalled == WAIT_OBJECT_0 + 1)
            return GetOverlappedResult(m_pipe.get(), &m_operation, transferred, FALSE);
        if (signalled == WAIT_OBJECT_0 + 2) {
            m_launched = true;
            const DWORD failure = m_launching->error;
            if (failure == ERROR_SUCCESS) {
                m_deadline.setRemainingTime(m_patience);
                continue;
            }
            m_dismissed = failure == ERROR_CANCELLED;
            m_ended = true;
        } else if (signalled != WAIT_TIMEOUT) {
            m_ended = true;
        }
        // Windows writes to m_operation until the operation has really ended.
        CancelIoEx(m_pipe.get(), &m_operation);
        GetOverlappedResult(m_pipe.get(), &m_operation, transferred, TRUE);
        return false;
    }
}

bool RequestPipe::accept()
{
    while (!m_ended && !m_deadline.hasExpired()) {
        m_operation = {.hEvent = m_event.get()};
        const bool connected = finish(ConnectNamedPipe(m_pipe.get(), &m_operation), QDeadlineTimer::Forever);
        if (connected) {
            const QByteArray hello = readLine(HelloSize, QDeadlineTimer(HelloTime));
            if (QJsonDocument::fromJson(hello)[u"ready"].toBool() && isAdministrator(m_pipe.get())) {
                m_accepted = true;
                return true;
            }
        }
        // Also after ERROR_NO_DATA: the client has already closed its end.
        if (!DisconnectNamedPipe(m_pipe.get()) && !connected)
            return false;
    }
    return false;
}

bool RequestPipe::write(const QByteArray &data)
{
    m_operation = {.hEvent = m_event.get()};
    DWORD written = 0;
    return finish(WriteFile(m_pipe.get(), data.constData(), DWORD(data.size()), nullptr, &m_operation),
                  QDeadlineTimer::Forever, &written)
        && written == DWORD(data.size());
}

QByteArray RequestPipe::readLine(qsizetype limit, QDeadlineTimer deadline)
{
    QByteArray line;
    std::array<char, 4096> buffer;
    while (line.size() <= limit) {
        m_operation = {.hEvent = m_event.get()};
        DWORD count = 0;
        if (!finish(ReadFile(m_pipe.get(), buffer.data(), DWORD(buffer.size()), nullptr, &m_operation), deadline, &count))
            return {};
        line.append(buffer.data(), count);
        if (const qsizetype end = line.indexOf('\n'); end >= 0)
            return line.first(end);
    }
    return {};
}
}

AdminAnswer sendAdminRequest(const QByteArray &method, const QString &path, const QByteArray &body,
                             const HelperLaunch &launch, const std::shared_ptr<void> &cancel,
                             std::chrono::milliseconds patience)
{
    std::array<quint32, 4> random;
    QRandomGenerator::system()->fillRange(random.data(), qsizetype(random.size()));
    const QString id = QString::fromLatin1(
        QByteArray(reinterpret_cast<const char *>(random.data()), sizeof random).toHex());
    const QString user = ownUser();
    const auto launching = std::make_shared<Launching>();
    RequestPipe pipe(cancel.get(), launching, patience);
    if (user.isEmpty() || !pipe.create(id, user))
        return {};

    // On another thread, because the helper may connect before the launch returns.
    std::thread([launching, launch, id, user] {
        launching->error = launch(id, user);
        SetEvent(launching->finished.get());
    }).detach();

    const QJsonDocument content = QJsonDocument::fromJson(body);
    const QJsonObject request{{u"method"_s, QString::fromLatin1(method)},
                              {u"path"_s, path},
                              {u"body"_s, content.isObject() ? QJsonValue(content.object()) : QJsonValue()}};
    QByteArray line;
    if (pipe.accept() && pipe.write(QJsonDocument(request).toJson(QJsonDocument::Compact) + '\n'))
        line = pipe.readLine(AnswerSize);
    if (pipe.dismissed())
        return {AdminAnswer::Refused, 0, {}};
    const QJsonDocument answer = QJsonDocument::fromJson(line);
    if (!answer.isObject())
        return {};
    return {AdminAnswer::Answered, answer[u"status"].toInt(), answer[u"body"].toObject()};
}
