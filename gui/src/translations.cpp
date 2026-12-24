#include "translations.h"

#include <QCoreApplication>
#include <QLibraryInfo>
#include <QTranslator>

using namespace Qt::StringLiterals;

void installTranslations(const QStringList &languages)
{
    for (const QString &name : languages) {
        const QString language = QLocale::languageToCode(QLocale(name).language());
        if (language == u"en") // in the code, so there is no file that QTranslator could find
            return;
        auto *program = new QTranslator(qApp);
        if (!program->load(u":/translations/ha-computer-link_"_s + language)) {
            delete program;
            continue;
        }
        auto *qt = new QTranslator(qApp);
        if (qt->load(u"qt_"_s + language, QLibraryInfo::path(QLibraryInfo::TranslationsPath)))
            QCoreApplication::installTranslator(qt);
        QCoreApplication::installTranslator(program);
        return;
    }
}
