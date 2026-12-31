import type { AppLocale } from "./locales";

type Messages = { bluefox: string; orangecat: string; robot: string; whitefox: string; skin: string; avatar: string; site: string; classic: string; whale: string; orb: string };

export const personalAppearanceMessages: Record<AppLocale, Messages> = {
    "zh-CN": { bluefox: "蓝狐", orangecat: "橘猫管家", robot: "小绿机器人", whitefox: "白狐少年", skin: "界面主题", avatar: "助手形象", site: "跟随站点", classic: "经典", whale: "鲸鱼娘", orb: "动态球" },
    "en-US": { bluefox: "Blue Fox", orangecat: "Tabby Butler", robot: "Green Robot", whitefox: "White Fox", skin: "Interface theme", avatar: "Assistant appearance", site: "Site default", classic: "Classic", whale: "Whale girl", orb: "Animated orb" },
    "fr-FR": {
        bluefox: "Renard bleu",
        orangecat: "Chat majordome",
        robot: "Robot vert",
        whitefox: "Renard blanc",
        skin: "Thème de l’interface",
        avatar: "Apparence de l’assistant",
        site: "Réglage du site",
        classic: "Classique",
        whale: "Fille baleine",
        orb: "Orbe animé",
    },
    "de-DE": {
        bluefox: "Blaufuchs",
        orangecat: "Katzenbutler",
        robot: "Grüner Roboter",
        whitefox: "Weißfuchs",
        skin: "Oberflächendesign",
        avatar: "Aussehen des Assistenten",
        site: "Website-Standard",
        classic: "Klassisch",
        whale: "Walmädchen",
        orb: "Animierte Kugel",
    },
    "ja-JP": {
        bluefox: "青いキツネ",
        orangecat: "茶トラの執事",
        robot: "緑のロボット",
        whitefox: "白いキツネ",
        skin: "画面テーマ",
        avatar: "アシスタントの外見",
        site: "サイトの設定に従う",
        classic: "クラシック",
        whale: "クジラ娘",
        orb: "アニメーション球体",
    },
    "ko-KR": { bluefox: "파란 여우", orangecat: "주황 고양이 집사", robot: "초록 로봇", whitefox: "흰 여우", skin: "화면 테마", avatar: "도우미 외형", site: "사이트 기본값", classic: "클래식", whale: "고래 소녀", orb: "움직이는 구체" },
};
