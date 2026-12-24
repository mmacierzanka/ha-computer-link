#include "singleinstance.h"

#include <QDBusConnection>
#include <QDBusMessage>
#include <QVariant>

using namespace Qt::StringLiterals;

namespace
{
const QString ObjectPath = u"/io/github/mmacierzanka/ha_computer_link"_s;
const QString Interface = u"org.freedesktop.Application"_s;
const QString TokenKey = u"activation-token"_s;
}

class Activation : public QObject
{
    Q_OBJECT
    Q_CLASSINFO("D-Bus Interface", "org.freedesktop.Application")

public Q_SLOTS:
    void Activate(const QVariantMap &platformData)
    {
        // Qt takes the token from here, without it Wayland doesn't let the window come to the front.
        qputenv("XDG_ACTIVATION_TOKEN", platformData[TokenKey].toString().toUtf8());
        Q_EMIT activated();
    }

Q_SIGNALS:
    void activated();
};

struct SingleInstance::Private {
    QString token;
    QDBusConnection bus = QDBusConnection::sessionBus();
    Activation activation;
};

QString SingleInstance::launchToken()
{
    return qEnvironmentVariable("XDG_ACTIVATION_TOKEN");
}

void SingleInstance::discardLaunchToken()
{
    qunsetenv("XDG_ACTIVATION_TOKEN");
}

SingleInstance::SingleInstance(const QString &token)
    : d(std::make_unique<Private>())
{
    d->token = token;
    connect(&d->activation, &Activation::activated, this, &SingleInstance::activated);
}

SingleInstance::~SingleInstance() = default;

bool SingleInstance::acquire(bool activate)
{
    d->bus.registerObject(ObjectPath, &d->activation, QDBusConnection::ExportAllSlots);
    if (!d->bus.isConnected() || d->bus.registerService(QStringLiteral(APP_ID)))
        return true;
    if (!activate)
        return false;
    QDBusMessage message = QDBusMessage::createMethodCall(QStringLiteral(APP_ID), ObjectPath, Interface, u"Activate"_s);
    message << QVariantMap{{TokenKey, d->token}};
    // An error may mean that the other instance was just quitting, so take over then.
    return d->bus.call(message).type() == QDBusMessage::ErrorMessage
        && d->bus.registerService(QStringLiteral(APP_ID));
}

void SingleInstance::release()
{
    d->bus.unregisterService(QStringLiteral(APP_ID));
}

#include "singleinstance.moc"
