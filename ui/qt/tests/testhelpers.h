#pragma once

#include "agentclient.h"
#include "fakedaemon.h"
#include "pairingdialog.h"
#include "servicecontrol.h"
#include "settingswindow.h"

#include <QAbstractButton>
#include <QCheckBox>
#include <QDateTime>
#include <QJsonArray>
#include <QJsonObject>
#include <QLabel>
#include <QLineEdit>
#include <QRegularExpression>
#include <QSpinBox>
#include <QTabWidget>
#include <QTemporaryDir>
#include <QTest>
#include <QUuid>

#include <algorithm>

using namespace Qt::StringLiterals;

inline const QByteArray Settings =
    R"({"shutdown_delay_seconds":15,"restart_delay_seconds":15,"restart_into_delay_seconds":15,"allow_notifications":true,"allow_unlock":false})";
inline const QString Url = u"https://ha.example.com"_s;
inline const QStringList Schemes{u"http"_s, u"https"_s, u"file"_s, u"javascript"_s};

inline QAbstractButton *button(const QWidget *window, const QString &text)
{
    const auto buttons = window->findChildren<QAbstractButton *>();
    for (QAbstractButton *candidate : buttons) {
        if (candidate->isVisible() && candidate->text().remove(u'&') == text)
            return candidate;
    }
    return nullptr;
}

inline bool shows(const QWidget *window, const QString &text)
{
    const auto labels = window->findChildren<QLabel *>();
    return std::any_of(labels.begin(), labels.end(),
                       [&text](const QLabel *label) { return label->isVisible() && label->text().contains(text); });
}

inline QString currentTab(const QWidget *window)
{
    const auto *tabs = window->findChild<QTabWidget *>();
    static const QRegularExpression mnemonic(u"&(?!&)"_s); // keeps one of "&&"
    return tabs->tabText(tabs->currentIndex()).remove(mnemonic);
}

inline void openTab(const QWidget *window, const QString &name)
{
    if (currentTab(window) != name)
        window->findChild<QTabWidget *>()->setCurrentIndex(name == u"General"         ? 0
                                                                : name == u"Other systems" ? 2
                                                                : name == u"About"         ? 3
                                                                                           : 1);
    QCOMPARE(currentTab(window), name);
}

inline QJsonObject pending(int seconds, const QString &type = u"poweroff"_s)
{
    const QString at = QDateTime::currentDateTimeUtc().addSecs(seconds).toString(Qt::ISODate);
    return {{u"shutdown"_s, QJsonObject{{u"at"_s, at}, {u"type"_s, type}}}};
}

// The `home_assistant` field of the status.
inline QJsonObject homeAssistant(const QString &state, const QString &url = Url, const QString &error = {},
                          const QString &message = u"For the log"_s)
{
    const QJsonValue problem =
        error.isEmpty() ? QJsonValue() : QJsonObject{{u"code"_s, error}, {u"message"_s, message}};
    return {{u"home_assistant"_s, QJsonObject{{u"state"_s, state},
                                              {u"since"_s, u"2026-12-22T18:00:00Z"_s},
                                              {u"url"_s, url},
                                              {u"page_url"_s, url},
                                              {u"error"_s, problem}}}};
}

inline const QJsonObject NotPaired{{u"home_assistant"_s, QJsonObject{{u"state"_s, u"not_paired"_s},
                                                             {u"since"_s, QJsonValue::Null},
                                                             {u"url"_s, QJsonValue::Null},
                                                             {u"page_url"_s, QJsonValue::Null},
                                                             {u"error"_s, QJsonValue::Null}}}};

inline QByteArray apiError(const QByteArray &code)
{
    return R"({"error":{"code":")" + code + R"(","message":"For the log"}})";
}

// What Home Assistant sends to show a notification.
inline QJsonObject message(const QString &id, const QJsonArray &buttons = {}, const QJsonValue &link = {})
{
    return {{u"id"_s, id}, {u"title"_s, u"Front door"_s}, {u"message"_s, u"Someone is there"_s}, {u"link"_s, link},
            {u"buttons"_s, buttons}};
}

inline QJsonObject answerButton(const QString &action, const QString &title, const QJsonValue &link = {})
{
    return {{u"action"_s, action}, {u"title"_s, title}, {u"link"_s, link}};
}

// The field with this label.
inline QLineEdit *field(const QWidget *window, const QString &label)
{
    const auto labels = window->findChildren<QLabel *>();
    for (const QLabel *candidate : labels) {
        if (candidate->text().remove(u'&') == label)
            return qobject_cast<QLineEdit *>(candidate->buddy());
    }
    return nullptr;
}

inline QSpinBox *spinBox(const QWidget *window, const QString &label)
{
    const auto labels = window->findChildren<QLabel *>();
    for (const QLabel *candidate : labels) {
        if (candidate->text().remove(u'&') == label)
            return qobject_cast<QSpinBox *>(candidate->buddy());
    }
    return nullptr;
}

inline QCheckBox *checkBox(const QWidget *window, const QString &text)
{
    const auto boxes = window->findChildren<QCheckBox *>();
    for (QCheckBox *candidate : boxes) {
        if (candidate->text().remove(u'&').contains(text))
            return candidate;
    }
    return nullptr;
}

// Set SCREENSHOT_DIR to keep pictures of the main states.
inline void screenshot(QWidget *window, const QString &name)
{
    const QString directory = qEnvironmentVariable("SCREENSHOT_DIR");
    if (!directory.isEmpty()) {
        QTest::qWait(100); // let the layout settle
        QVERIFY(window->grab().save(directory + u'/' + name + u".png"_s));
    }
}

inline QString socketPath()
{
#ifdef Q_OS_WIN
    static const QString path = uR"(\\.\pipe\ha-computer-link-test-)"_s + QUuid::createUuid().toString(QUuid::Id128);
    return path;
#else
    static const QTemporaryDir directory;
    return directory.filePath(u"agent.sock"_s);
#endif
}

struct Fixture {
    AgentClient client{socketPath()};
    ServiceControl service{&client};
    SettingsWindow window{&client, &service};

    Fixture() { client.connectToAgent(); }
};

inline PairingDialog *pairingDialog(const SettingsWindow &window) { return window.findChild<PairingDialog *>(); }

inline void submitPairing(const SettingsWindow &window, const QString &url, const QString &code)
{
    const PairingDialog *dialog = pairingDialog(window);
    field(dialog, u"Address:"_s)->setText(url);
    field(dialog, u"Code:"_s)->setText(code);
    button(dialog, u"Pair"_s)->click();
}
