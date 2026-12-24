#include "desktopnotification.h"

#include "toast.h"

#include <QCoreApplication>
#include <QDesktopServices>
#include <QHash>
#include <QPointer>
#include <QUuid>

#include <unknwn.h>

#include <winrt/Windows.Data.Xml.Dom.h>
#include <winrt/Windows.Foundation.Collections.h>
#include <winrt/Windows.Foundation.h>
#include <winrt/Windows.UI.Notifications.h>

#include <notificationactivationcallback.h>

#include <utility>

// Windows shows toasts only for an application ID that is registered, and keeps them in the notification center only if
// a COM class for clicks is registered too. The installer does both, see the table of fixed names in CLAUDE.md. The
// program itself registers nothing outside its own process.

using namespace Qt::StringLiterals;
using namespace winrt::Windows::UI::Notifications;

namespace
{
constexpr auto AppId = L"" APP_ID;
constexpr auto Group = L"notifications";
// {3C18C890-24E6-41D3-825E-97F006AB2619}
constexpr CLSID ActivatorId{0x3c18c890, 0x24e6, 0x41d3, {0x82, 0x5e, 0x97, 0xf0, 0x06, 0xab, 0x26, 0x19}};

winrt::hstring toHstring(const QString &text)
{
    return winrt::hstring(text.toStdWString());
}

QString fromHstring(const winrt::hstring &text)
{
    return QString::fromWCharArray(text.data(), qsizetype(text.size()));
}

void warn(const char *what, const winrt::hresult_error &error)
{
    qWarning("%s: 0x%08x %ls", what, unsigned(error.code()), error.message().c_str());
}

// What is on the screen or in the notification center, by the tag. Only for the main thread.
QHash<QString, DesktopNotification *> &shown()
{
    static QHash<QString, DesktopNotification *> notifications;
    return notifications;
}

// Windows reports a click by both ways, the class and the event of the toast, on any thread. The second one finds
// nothing, because the notification is closed by then.
void activate(const QString &arguments)
{
    QMetaObject::invokeMethod(
        qApp,
        [arguments] {
            const QString tag = arguments.section(u';', 0, 0);
            const QString target = arguments.section(u';', 1);
            const QPointer<DesktopNotification> notification = shown().value(tag);
            if (!notification)
                return;
            if (target == u"click")
                Q_EMIT notification->clicked();
            else
                Q_EMIT notification->buttonClicked(target.toInt());
            if (notification)
                notification->close();
        },
        Qt::QueuedConnection);
}

struct Activator : winrt::implements<Activator, INotificationActivationCallback> {
    HRESULT __stdcall Activate(LPCWSTR, LPCWSTR arguments, const NOTIFICATION_USER_INPUT_DATA *, ULONG) noexcept override
    {
        activate(QString::fromWCharArray(arguments));
        return S_OK;
    }
};

struct ActivatorFactory : winrt::implements<ActivatorFactory, IClassFactory> {
    HRESULT __stdcall CreateInstance(IUnknown *outer, REFIID interfaceId, void **result) noexcept override
    {
        *result = nullptr;
        return outer ? CLASS_E_NOAGGREGATION : winrt::make<Activator>()->QueryInterface(interfaceId, result);
    }
    HRESULT __stdcall LockServer(BOOL) noexcept override { return S_OK; }
};

void registerActivator()
{
    DWORD registration = 0;
    static const HRESULT registered = CoRegisterClassObject(
        ActivatorId, winrt::make<ActivatorFactory>().get(), CLSCTX_LOCAL_SERVER, REGCLS_MULTIPLEUSE, &registration);
    if (FAILED(registered))
        qWarning("Clicks in the notification center won't work: 0x%08x", unsigned(registered));
}

ToastNotifier createNotifier()
{
    registerActivator();
    ToastNotifier notifier = ToastNotificationManager::CreateToastNotifier(AppId);
    // Left by a program that was killed. Nothing handles their buttons any more.
    try {
        ToastNotificationManager::History().Clear(AppId);
    } catch (const winrt::hresult_error &error) {
        warn("Old notifications can't be removed", error);
    }
    return notifier;
}

ToastNotifier &notifier()
{
    struct Holder {
        ToastNotifier notifier;
    };
    static Holder &holder = *new Holder{createNotifier()}; // Qt ends COM before static objects are destroyed
    return holder.notifier;
}
}

struct DesktopNotification::Private {
    Kind kind;
    QString title;
    QString text;
    Urgency urgency = Urgency::Normal;
    QStringList buttons;
    const QString tag = QUuid::createUuid().toString(QUuid::Id128);
    ToastNotification toast = nullptr;
    bool closed = false;

    void send();
    void remove();
    bool isInHistory() const;
};

void DesktopNotification::Private::send()
{
    winrt::Windows::Data::Xml::Dom::XmlDocument content;
    content.LoadXml(toHstring(toastXml(tag, title, text, urgency, buttons)));
    ToastNotification created(content);
    created.Tag(toHstring(tag));
    created.Group(Group);
    created.ExpiresOnReboot(true); // also when nothing can remove it before
    created.Activated([](const auto &, const winrt::Windows::Foundation::IInspectable &arguments) {
        if (const auto activated = arguments.try_as<ToastActivatedEventArgs>())
            activate(fromHstring(activated.Arguments()));
    });
    // It also comes when the toast only moves from the screen to the notification center, where it can still be clicked.
    created.Dismissed([tag = tag](const auto &, const auto &) {
        QMetaObject::invokeMethod(
            qApp,
            [tag] {
                DesktopNotification *notification = shown().value(tag);
                if (notification && !notification->d->isInHistory())
                    notification->close();
            },
            Qt::QueuedConnection);
    });
    created.Failed([tag = tag](const auto &, const ToastFailedEventArgs &failure) {
        qWarning("Windows didn't show a notification: 0x%08x", unsigned(failure.ErrorCode()));
        QMetaObject::invokeMethod(
            qApp,
            [tag] {
                if (DesktopNotification *notification = shown().value(tag))
                    notification->close();
            },
            Qt::QueuedConnection);
    });
    notifier().Show(created);
    toast = created;
}

void DesktopNotification::Private::remove()
{
    if (!toast)
        return;
    const auto attempt = [](const auto &call) {
        try {
            call();
        } catch (const winrt::hresult_error &error) {
            if (error.code() != HRESULT_FROM_WIN32(ERROR_NOT_FOUND)) // the user has just closed it
                warn("A notification can't be removed", error);
        }
    };
    // Apart, because one that is only in the notification center must go even if it can't be hidden.
    attempt([this] { notifier().Hide(toast); });
    attempt([this] { ToastNotificationManager::History().Remove(toHstring(tag), Group, AppId); });
    toast = nullptr;
}

bool DesktopNotification::Private::isInHistory() const
{
    try {
        for (const ToastNotification &shownToast : ToastNotificationManager::History().GetHistory(AppId)) {
            if (fromHstring(shownToast.Tag()) == tag)
                return true;
        }
    } catch (const winrt::hresult_error &error) {
        warn("The notification center can't be read", error);
    }
    return false;
}

void DesktopNotification::prepare()
{
    try {
        notifier();
    } catch (const winrt::hresult_error &error) {
        warn("Windows can't show notifications", error);
    }
    // At logoff Windows ends the program right after this signal, without destructors.
    connect(qApp, &QCoreApplication::aboutToQuit, qApp, [] {
        const QList<DesktopNotification *> notifications = shown().values();
        for (DesktopNotification *notification : notifications)
            notification->close();
    });
}

bool DesktopNotification::updatesQuietly()
{
    return false;
}

DesktopNotification::DesktopNotification(Kind kind, const QString &title, const QString &text, QObject *parent)
    : QObject(parent)
    , d(std::make_unique<Private>(kind, title, text))
{
}

DesktopNotification::~DesktopNotification()
{
    shown().remove(d->tag);
    d->remove();
}

void DesktopNotification::setUrgency(Urgency urgency)
{
    d->urgency = urgency;
}

// Windows doesn't show what a click does.
void DesktopNotification::setClickLabel(const QString &)
{
}

void DesktopNotification::setButtons(const QStringList &labels)
{
    d->buttons = labels;
}

void DesktopNotification::show()
{
    shown()[d->tag] = this;
    try {
        d->send();
    } catch (const winrt::hresult_error &error) {
        warn("Windows can't show a notification", error);
        QMetaObject::invokeMethod(this, &DesktopNotification::close, Qt::QueuedConnection);
    }
}

// Never needed, because updatesQuietly() is false.
void DesktopNotification::update(const QString &)
{
}

void DesktopNotification::close()
{
    if (std::exchange(d->closed, true))
        return;
    shown().remove(d->tag);
    d->remove();
    Q_EMIT closed();
    deleteLater();
}

void DesktopNotification::openUrl(const QUrl &url) const
{
    QDesktopServices::openUrl(url);
}
