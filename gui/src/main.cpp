#include "agentclient.h"
#include "servicecontrol.h"
#include "settingswindow.h"
#include "tray.h"

#include <QApplication>
#include <QCommandLineParser>
#include <QDBusConnection>
#include <QDBusMessage>
#include <QEventLoop>
#include <QTimer>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

namespace
{
const QString ObjectPath = u"/io/github/mmacierzanka/ha_pc_agent"_s;
const QString Interface = u"org.freedesktop.Application"_s;
const QString TokenKey = u"activation-token"_s;

// Whether the icon is of any use after login. When systemd doesn't tell, assume it is.
bool needsIcon(const ServiceInfo &service)
{
    return service.unitFileState.startsWith(u"enabled")
        || (service.activeState != u"inactive" && service.activeState != u"failed");
}
}

// Lets a second launch bring up the window of the running instance.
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

int main(int argc, char *argv[])
{
    const QString activationToken = qEnvironmentVariable("XDG_ACTIVATION_TOKEN");

    QApplication app(argc, argv);
    QApplication::setApplicationName(u"ha-pc-agent"_s); // also the name of the .notifyrc file
    QApplication::setApplicationDisplayName(u"HA PC Agent"_s);
    QApplication::setApplicationVersion(QStringLiteral(APP_VERSION));
    QApplication::setDesktopFileName(QStringLiteral(APP_ID));
    QApplication::setWindowIcon(QIcon(u":/icons/%1.svg"_s.arg(QStringLiteral(APP_ID))));
    // The tray icon outlives the window and background jobs, e.g. of the file dialog.
    QApplication::setQuitOnLastWindowClosed(false);
    QApplication::setQuitLockEnabled(false);

    QCommandLineParser parser;
    parser.setApplicationDescription(QApplication::translate("main", "Lets Home Assistant shut down this computer."));
    parser.addHelpOption();
    parser.addVersionOption();
    const QCommandLineOption background(u"background"_s,
                                        QApplication::translate("main", "Start only the tray icon, without a window. "
                                                                        "Quit if the service is disabled."));
    parser.addOption(background);
    parser.process(app);

    QDBusConnection bus = QDBusConnection::sessionBus();
    Activation activation;
    bus.registerObject(ObjectPath, &activation, QDBusConnection::ExportAllSlots);
    if (bus.isConnected() && !bus.registerService(QStringLiteral(APP_ID))) {
        if (parser.isSet(background))
            return 0;
        QDBusMessage message =
            QDBusMessage::createMethodCall(QStringLiteral(APP_ID), ObjectPath, Interface, u"Activate"_s);
        message << QVariantMap{{TokenKey, activationToken}};
        // An error may mean that the other instance was just quitting, so take over then.
        if (bus.call(message).type() != QDBusMessage::ErrorMessage || !bus.registerService(QStringLiteral(APP_ID)))
            return 0;
    }

    AgentClient client(qEnvironmentVariable("HA_PC_AGENT_SOCKET", u"/run/ha-pc-agent/agent.sock"_s));
    ServiceControl service(&client);
    SettingsWindow window(&client, &service);
    QObject::connect(&activation, &Activation::activated, &window, &SettingsWindow::present);

    if (parser.isSet(background)) {
        QEventLoop decision;
        QObject::connect(&service, &ServiceControl::changed, &decision, &QEventLoop::quit);
        QObject::connect(&activation, &Activation::activated, &decision, &QEventLoop::quit);
        QTimer::singleShot(5s, &decision, &QEventLoop::quit); // no answer comes without a system bus
        decision.exec();
        if (!window.isVisible() && !needsIcon(service.info())) {
            bus.unregisterService(QStringLiteral(APP_ID)); // lets a launch at this very moment take over
            return 0;
        }
    }

    Tray tray(&client);
    QObject::connect(&tray, &Tray::settingsRequested, &window, &SettingsWindow::present);

    client.connectToAgent();
    if (!parser.isSet(background))
        window.present();
    return QApplication::exec();
}

#include "main.moc"
