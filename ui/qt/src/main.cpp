#include "agentclient.h"
#include "desktopnotification.h"
#include "notifications.h"
#include "servicecontrol.h"
#include "settingswindow.h"
#include "singleinstance.h"
#include "translations.h"
#include "tray.h"

#include <QApplication>
#include <QCommandLineParser>
#include <QEventLoop>
#include <QSystemTrayIcon>
#include <QTimer>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

int main(int argc, char *argv[])
{
    const QString launchToken = SingleInstance::launchToken();

    QApplication app(argc, argv);
    installTranslations();
    QApplication::setApplicationName(u"ha-computer-link"_s); // also the name of the .notifyrc file
    QApplication::setApplicationDisplayName(u"HA Computer Link"_s);
    QApplication::setApplicationVersion(QStringLiteral(APP_VERSION));
    QApplication::setDesktopFileName(QStringLiteral(APP_ID));
    QApplication::setWindowIcon(QIcon(u":/icons/%1.svg"_s.arg(QStringLiteral(APP_ID))));
    // The tray icon outlives the window and background jobs.
    QApplication::setQuitOnLastWindowClosed(false);
    QApplication::setQuitLockEnabled(false);

    QCommandLineParser parser;
    parser.setApplicationDescription(QApplication::translate("main", "Connects this computer to Home Assistant."));
    parser.addHelpOption();
    parser.addVersionOption();
    const QCommandLineOption background(u"background"_s,
                                        QApplication::translate("main", "Start only the tray icon, without a window. "
                                                                        "Quit if the service is disabled."));
    parser.addOption(background);
#ifdef Q_OS_WIN
    // COM adds this when a click on a notification left by a crash starts the program.
    QCommandLineOption embedding(u"Embedding"_s);
    embedding.setFlags(QCommandLineOption::HiddenFromHelp);
    parser.addOption(embedding);
    parser.setSingleDashWordOptionMode(QCommandLineParser::ParseAsLongOptions);
    parser.process(app);
    const bool inBackground = parser.isSet(background) || parser.isSet(embedding);
#else
    parser.process(app);
    const bool inBackground = parser.isSet(background);
#endif

    SingleInstance instance(launchToken);
    if (!instance.acquire(!inBackground))
        return 0;
    DesktopNotification::prepare();

    AgentClient client(qEnvironmentVariable("HA_COMPUTER_LINK_SOCKET", QStringLiteral(DEFAULT_SOCKET)));
    ServiceControl service(&client);
    SettingsWindow window(&client, &service);
    QObject::connect(&instance, &SingleInstance::activated, &window, &SettingsWindow::present);

    if (inBackground) {
        QEventLoop decision;
        QObject::connect(&service, &ServiceControl::changed, &decision, &QEventLoop::quit);
        QObject::connect(&instance, &SingleInstance::activated, &decision, &QEventLoop::quit);
        QTimer::singleShot(5s, &decision, &QEventLoop::quit); // no answer comes without a system bus
        decision.exec();
        if (!window.isVisible() && !service.info().inUse()) {
            instance.release();
            return 0;
        }
    }

    Tray tray(&client, &service);
    QObject::connect(&tray, &Tray::settingsRequested, &window, &SettingsWindow::present);

    const Notifications notifications(&client);
    client.connectToAgent();
    if (!inBackground) {
        if (QSystemTrayIcon::isSystemTrayAvailable())
            window.presentUnlessPaired();
        else
            window.present();
    }
    return QApplication::exec();
}
